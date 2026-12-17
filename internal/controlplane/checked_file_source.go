// This file reads source from the commits already selected by an owner review.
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
)

// retiredFileSelection identifies the repository and version the cleanup read permits.
type retiredFileSelection struct {
	repo, prefix string
	base         genhighbay.RepositoryCommit
}

// GetTestRepairFileSource opens the checked version of a listed repair file.
// For a deletion it opens the starting version, where the file still exists.
func (c *ControlPlane) GetTestRepairFileSource(
	ctx context.Context, p *genhighbay.GetTestRepairFileSourcePayload,
) (*genhighbay.CheckedFileSource, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if err := validateCheckedFilePath(p.Path); err != nil {
		return nil, err
	}
	repair, file, err := c.repairFileSelection(p.RepairID, p.CandidateCommit, p.Path)
	if err != nil {
		return nil, err
	}
	return c.readCheckedSource(ctx, func(work context.Context) (*genhighbay.CheckedFileSource, error) {
		before, after, err := checkedRepairFileLeaves(work, repair, file)
		if err != nil {
			return nil, err
		}
		commit, leaf := p.CandidateCommit, after.leaf
		if file.Change == "deleted" {
			commit, leaf = repair.Target.Commit, before.leaf
		}
		result, err := checkedSourceContent(work, repair.Repo, commit, p.Path, leaf)
		if err != nil {
			return nil, err
		}
		current, currentFile, err := c.repairFileSelection(p.RepairID, p.CandidateCommit, p.Path)
		if err != nil {
			return nil, err
		}
		if currentFile != file || current.Repo != repair.Repo || current.Prefix != repair.Prefix ||
			current.Target.Commit != repair.Target.Commit {
			return nil, genhighbay.MakeConflict(errors.New("the checked file changed; reopen the repair review"))
		}
		return result, nil
	})
}

// GetLegacyCleanupFileSource opens a retired file at the migration commit it
// was deleted from. Both the saved list and the checked deletion must agree.
func (c *ControlPlane) GetLegacyCleanupFileSource(
	ctx context.Context, p *genhighbay.GetLegacyCleanupFileSourcePayload,
) (*genhighbay.CheckedFileSource, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if err := validateCheckedFilePath(p.Path); err != nil {
		return nil, err
	}
	selected, err := c.retiredFileSelection(p.CleanupID, p.CandidateCommit, p.Path)
	if err != nil {
		return nil, err
	}
	return c.readCheckedSource(ctx, func(work context.Context) (*genhighbay.CheckedFileSource, error) {
		if err := requireCheckedRepository(work, selected.repo); err != nil {
			return nil, err
		}
		name := path.Join(selected.prefix, p.Path)
		_, remains, err := readCommittedLeaf(work, selected.repo, string(p.CandidateCommit), name)
		if err != nil {
			return nil, err
		}
		leaf, found, err := readCommittedLeaf(work, selected.repo, string(selected.base), name)
		if err != nil {
			return nil, err
		}
		if remains || !found || leaf.mode == "040000" {
			return nil, genhighbay.MakeConflict(errors.New("the file does not match the checked deletion; reopen the cleanup review"))
		}
		result, err := checkedSourceContent(work, selected.repo, selected.base, p.Path, leaf)
		if err != nil {
			return nil, err
		}
		current, err := c.retiredFileSelection(p.CleanupID, p.CandidateCommit, p.Path)
		if err != nil {
			return nil, err
		}
		if current != selected {
			return nil, genhighbay.MakeConflict(errors.New("the checked deletion changed; reopen the cleanup review"))
		}
		return result, nil
	})
}

// validateCheckedFilePath rejects ambiguous or escaping module paths before Git.
func validateCheckedFilePath(name string) error {
	if !fs.ValidPath(name) || name == "." || strings.ContainsRune(name, 0) {
		return genhighbay.MakeUnprocessable(errors.New("select a valid module-relative file path"))
	}
	return nil
}

// requireCheckedRepository resolves the recorded root without entering the
// original module directory or making a different checkout its substitute.
func requireCheckedRepository(ctx context.Context, root string) error {
	repo, prefix, err := resolveStarterRepo(ctx, root)
	if err != nil {
		return err
	}
	if repo != root || prefix != "" {
		return errors.New("the recorded repository root is unavailable")
	}
	return nil
}

// readCheckedSource bounds the complete read and records actual Git failures.
func (c *ControlPlane) readCheckedSource(ctx context.Context,
	read func(context.Context) (*genhighbay.CheckedFileSource, error),
) (*genhighbay.CheckedFileSource, error) {
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_checked_file_source")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	result, err := read(work)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if expectedRequestRefusal(err) {
			return nil, err
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "read checked file source")
		return nil, genhighbay.MakeUnavailable(errors.New("the selected version could not be read from the recorded repository"))
	}
	if reason, omitted := result.Content.AsOmitted(); omitted {
		span.SetAttributes(attribute.String("highbay.checked_file_source.omitted", string(reason)))
	}
	return result, nil
}

// checkedSourceContent sends one blob within the existing committed-file limit.
// A non-regular Git object never reaches the blob reader.
func checkedSourceContent(ctx context.Context, repo string, commit genhighbay.RepositoryCommit,
	name string, leaf committedLeaf,
) (*genhighbay.CheckedFileSource, error) {
	result := &genhighbay.CheckedFileSource{Commit: commit, Path: name}
	if !leaf.regular() {
		result.Content.SetOmitted("non_text")
		return result, nil
	}
	text, omitted, err := readCommittedText(ctx, repo, leaf, gitReadMaxOutput)
	if err != nil {
		return nil, err
	}
	if omitted != "" {
		result.Content.SetOmitted(omitted)
	} else {
		result.Content.SetText(genhighbay.CheckedFileTextBranchText(text))
	}
	return result, nil
}

// retiredFileSelection resolves the exact listed deletion before and after Git.
func (c *ControlPlane) retiredFileSelection(id genhighbay.LegacyCleanupID,
	candidate genhighbay.RepositoryCommit, name string,
) (retiredFileSelection, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	feature, err := c.legacyCleanupByID(id)
	if err != nil {
		return retiredFileSelection{}, err
	}
	migration := feature.Delivery.Migration
	cleanup := migration.Cleanup
	if cleanup.Candidate == nil || cleanup.State == "discarding" || cleanup.State == "discarded" {
		return retiredFileSelection{}, genhighbay.MakeNotFound(errors.New("there is no saved cleanup file to inspect"))
	}
	if cleanup.Candidate.Commit != candidate {
		return retiredFileSelection{}, genhighbay.MakeConflict(errors.New("the checked candidate changed; reopen the cleanup review"))
	}
	if !slices.Contains(cleanup.Candidate.RetiredFiles, name) {
		return retiredFileSelection{}, genhighbay.MakeNotFound(errors.New("this path is not in the cleanup's retired files"))
	}
	return retiredFileSelection{repo: migration.Repo, prefix: migration.Prefix, base: cleanup.Base}, nil
}
