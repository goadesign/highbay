// This file serves a prepared merge to the project owner without reading live
// working files or running the integration again for each selected path.
package controlplane

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
)

const (
	// mergeReviewDirectory contains private objects for the open build's reviews.
	mergeReviewDirectory = "merge-reviews"
	// mergeReviewPageSize bounds the path list returned to the browser.
	mergeReviewPageSize = 15
)

// PrepareMergeReview records any proven earlier landing before preparing an
// eligible verification for the project's checkout. Equivalent results reuse
// the existing private comparison.
func (c *ControlPlane) PrepareMergeReview(
	ctx context.Context, p *genhighbay.PrepareMergeReviewPayload,
) (*genhighbay.MergeReview, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.prepare_merge_review")
	defer span.End()
	owner, run, err := c.mergeReviewRun(ctx, p.RunID)
	if err != nil {
		return nil, err
	}
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	approval, approvalErr := c.reviewRunApproval(ctx, owner, run.Request, run.State)
	targetID := run.Request.StoryContext.TargetID
	c.workspaceMu.RLock()
	c.mu.Lock()
	var finished BuildIdentity
	defer func() {
		c.mu.Unlock()
		c.workspaceMu.RUnlock()
		c.finishMergeWorkers(ctx, team, finished)
	}()
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, mergeReviewReadError(ctx, err)
	}
	landing, finished, err := c.recoverMergeBeforeReview(work, state, owner, targetID)
	if err != nil {
		return nil, mergeReviewReadError(ctx, err)
	}
	var mergedBranch string
	if landing != nil {
		mergedBranch = landing.Branch
	} else {
		for _, build := range state.Finished {
			if build.Merge != nil && build.Merge.Landing != nil && slices.ContainsFunc(build.Targets, func(target buildTarget) bool {
				return target.ID == targetID
			}) {
				mergedBranch = build.Merge.Landing.Branch
				break
			}
		}
	}
	if mergedBranch != "" {
		return nil, genhighbay.MakeMergeAlreadyRecorded(fmt.Errorf("This build already merged into %q.", mergedBranch))
	}
	if approvalErr != nil {
		return nil, mergeReviewReadError(ctx, approvalErr)
	}
	if blocked, ok := approval.AsBlocked(); ok {
		return nil, genhighbay.MakeNotApproved(errors.New(blocked.Reason))
	}
	if _, unverified := approval.AsUnverified(); unverified {
		return nil, genhighbay.MakeNotApproved(errors.New("Verify the build again before reviewing its merge."))
	}

	inputs, slot, err := c.selectMergeReview(work, owner, run)
	if err != nil {
		return nil, mergeReviewReadError(ctx, err)
	}
	if err := os.MkdirAll(slot, 0o700); err != nil {
		return nil, mergeReviewReadError(ctx, err)
	}
	prepared, _, err := prepareMergeReview(work, slot, inputs)
	if err != nil {
		return nil, mergeReviewReadError(ctx, err)
	}
	if err := checkMergeTip(work, inputs.repo, inputs.branch, inputs.base); err != nil {
		return nil, mergeReviewReadError(ctx, err)
	}
	return &genhighbay.MergeReview{
		ID:          genhighbay.MergeReviewID(prepared.ID),
		Destination: &genhighbay.BranchCommit{Branch: inputs.branch, HeadCommit: inputs.base},
	}, nil
}

// ListMergeReviewFiles pages the same prepared comparison. Only the first
// page counts all matches. No read recreates or publishes a prepared store.
func (c *ControlPlane) ListMergeReviewFiles(
	ctx context.Context, p *genhighbay.ListMergeReviewFilesPayload,
) (*genhighbay.MergeReviewFiles, error) {
	var page *genhighbay.MergeReviewFiles
	err := c.readMergeReview(ctx, p.RunID, p.ReviewID, func(work context.Context, comparison mergeComparison) error {
		var err error
		page, err = mergeReviewFilePage(work, comparison.files(), p.Offset, p.Query)
		return err
	})
	return page, err
}

// GetMergeReviewFile opens one changed path from the exact reviewed trees.
// An unchanged path cannot be read with this operation.
func (c *ControlPlane) GetMergeReviewFile(
	ctx context.Context, p *genhighbay.GetMergeReviewFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	var result *genhighbay.FileChangeDetail
	err := c.readMergeReview(ctx, p.RunID, p.ReviewID, func(work context.Context, comparison mergeComparison) error {
		path, err := base64.RawURLEncoding.Strict().DecodeString(string(p.File))
		if err != nil || !validWorkingCopyPath(string(path)) {
			return genhighbay.MakeUnprocessable(errors.New("Select a file from this merge comparison."))
		}
		detail, found, err := comparison.files().file(work, string(path))
		if err != nil {
			return err
		}
		if !found {
			return genhighbay.MakeNotFound(errors.New("The selected path does not change in this comparison."))
		}
		result = &genhighbay.FileChangeDetail{Before: detail.before, After: detail.after, Patch: detail.patch}
		return nil
	})
	return result, err
}

// readMergeReview holds the build and its artifact through one file read.
// It rechecks the checkout before returning so the response names a current offer.
func (c *ControlPlane) readMergeReview(
	ctx context.Context, runID string, id genhighbay.MergeReviewID,
	read func(context.Context, mergeComparison) error,
) error {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_merge_review")
	defer span.End()
	owner, run, err := c.mergeReviewRun(ctx, runID)
	if err != nil {
		return mergeReviewReadError(ctx, err)
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	inputs, slot, err := c.selectMergeReview(work, owner, run)
	if err != nil {
		return mergeReviewChangedInput(ctx, err)
	}
	prepared, err := currentMergeReview(work, slot, inputs, id)
	if err != nil {
		return mergeReviewReadError(ctx, err)
	}
	if err := read(work, prepared.comparison(slot, inputs.base)); err != nil {
		return mergeReviewReadError(ctx, err)
	}
	if err := checkMergeTip(work, inputs.repo, inputs.branch, inputs.base); err != nil {
		return mergeReviewChangedInput(ctx, err)
	}
	return nil
}

// mergeReviewRun enforces the browser-owner boundary before opening a saved
// run. The underlying report is never returned by these endpoints.
func (c *ControlPlane) mergeReviewRun(
	ctx context.Context, runID string,
) (Principal, verifyrun.Run, error) {
	owner, ok := PrincipalFromContext(ctx)
	if !ok || owner.Kind != CallerUser {
		return Principal{}, verifyrun.Run{}, genhighbay.MakeForbidden(errors.New("Only the project owner can review a merge."))
	}
	req, state, err := c.readOwnedVerificationRun(owner, runID, trace.SpanFromContext(ctx))
	if err != nil {
		return Principal{}, verifyrun.Run{}, mergeReviewReadError(ctx, err)
	}
	return owner, verifyrun.Run{Request: req, State: state}, nil
}

// selectMergeReview resolves the exact eligible target and reads the inputs
// shared with merge execution. Callers hold the workspace and card locks.
func (c *ControlPlane) selectMergeReview(
	ctx context.Context, owner Principal, run verifyrun.Run,
) (mergeReviewInputs, string, error) {
	approval := mergeRunApproval(run)
	selected, err := c.approvalBuild(owner, approval, run)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	workspace := c.activeWorkspaceDir
	_, root, err := openModuleRootWithIdentity(workspace, c.boundWorkspaceDev, c.boundWorkspaceIno)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	if err := root.Close(); err != nil {
		return mergeReviewInputs{}, "", err
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	branch, attached, err := checkedOutBranch(ctx, repo)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	if !attached {
		return mergeReviewInputs{}, "", genhighbay.MakeDetachedHead(
			errors.New("Check out the branch that should receive this verified result."))
	}
	tip, err := runGitRead(ctx, repo, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	base := strings.TrimSpace(string(tip))
	if err := c.cards.checkArchitectureRepairMerge(selected.target.buildTarget, branch, base); err != nil {
		return mergeReviewInputs{}, "", err
	}
	evidence, err := c.mergedDesignEvidence(workspace, selected.target.buildTarget, run)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	layouts, err := mergeDesignLayouts(selected.record, selected.card.RequestRevision)
	if err != nil {
		return mergeReviewInputs{}, "", err
	}
	slot := filepath.Join(c.cards.dir, mergeReviewDirectory, mergeReviewBuildKey(selected.build.Number, selected.build.StartedAt),
		mergeReviewID(selected.target.ID, ""))
	var recovery genhighbay.MergeReviewID
	if attempt := selected.build.MergeAttempt; attempt != nil && attempt.Unconfirmed && attempt.RunID == run.Request.RunID {
		recovery = attempt.ReviewID
	}
	return mergeReviewInputs{
		repo: repo, prefix: prefix, branch: branch, base: base,
		evidence: evidence, layouts: layouts, recovery: recovery,
	}, slot, nil
}

// currentMergeReview permits only the record for the still-current inputs.
// It reads the small record and leaves its Git object store unchanged.
func currentMergeReview(
	ctx context.Context, dir string, inputs mergeReviewInputs, id genhighbay.MergeReviewID,
) (result mergeReviewPreparation, retErr error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return mergeReviewPreparation{}, staleMergeReview()
	}
	if err != nil {
		return mergeReviewPreparation{}, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	saved, err := readMergeReviewPreparation(root)
	if err != nil {
		return mergeReviewPreparation{}, err
	}
	if saved.ID == "" || saved.ID != string(id) {
		return mergeReviewPreparation{}, staleMergeReview()
	}
	source, err := mergeReviewSourceKey(ctx, inputs)
	if err != nil {
		return mergeReviewPreparation{}, err
	}
	if !strings.HasPrefix(saved.Inputs, source+".") {
		return mergeReviewPreparation{}, staleMergeReview()
	}
	key, err := mergeReviewInputKey(ctx, inputs, source, saved.DesignPath)
	if err != nil {
		return mergeReviewPreparation{}, err
	}
	if saved.Inputs != key {
		return mergeReviewPreparation{}, staleMergeReview()
	}
	return saved, nil
}

// mergeDesignLayouts selects the saved layout for the exact agreed revision.
func mergeDesignLayouts(
	record storedChangeCard, revision string,
) (map[string]json.RawMessage, error) {
	if record.card.RequestRevision == revision {
		return record.diagramLayouts, nil
	}
	archived := record.designHistory[revision]
	if len(archived.AgreedLayout) == 0 {
		return archived.Layouts, nil
	}
	layouts, err := decodeStrictRawObject(archived.AgreedLayout)
	if err != nil {
		return nil, fmt.Errorf("read the approved revision's diagram layout: %w", err)
	}
	return layouts, nil
}

// mergeRunApproval derives the full approval inputs from the saved run.
func mergeRunApproval(run verifyrun.Run) *genhighbay.ApproveMergePayload {
	return &genhighbay.ApproveMergePayload{
		ChangeID: run.Request.ChangeID, RequestRevision: run.Request.Plan.RequestRevision,
		TargetID: genhighbay.BuildTargetID(run.Request.StoryContext.TargetID), RunID: run.Request.RunID,
		CandidateCommit: run.Request.Plan.CandidateCommit, ReportDigest: run.State.Report.Digest,
	}
}

// mergeReviewBuildKey keeps older builds' private comparison objects separate.
func mergeReviewBuildKey(number int, started time.Time) string {
	return strconv.Itoa(number) + "-" + strconv.FormatInt(started.UnixNano(), 10)
}

// recoverClosedMergeReviews retires objects whose closure was saved before
// the previous process could remove them. Authoritative build history names
// each exact directory to remove. Unreadable history leaves its objects alone.
func (s *cardStore) recoverClosedMergeReviews() (retErr error) {
	root, err := os.OpenRoot(filepath.Join(s.dir, mergeReviewDirectory))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	state, err := s.loadProjectBuilds()
	if err != nil {
		return err
	}
	for _, build := range state.Finished {
		if err := root.RemoveAll(mergeReviewBuildKey(build.Number, build.StartedAt)); err != nil {
			return fmt.Errorf("retire closed build's merge comparisons: %w", err)
		}
	}
	return nil
}

// mergeReviewFilePage streams the selected comparison's matching paths. A
// first page counts to the end; later pages stop after finding the next match.
func mergeReviewFilePage(
	ctx context.Context, comparison committedFileComparison, offset int, query *string,
) (*genhighbay.MergeReviewFiles, error) {
	search := ""
	if query != nil {
		search = strings.ToLower(*query)
	}
	result := &genhighbay.MergeReviewFiles{Files: make([]*genhighbay.MergeReviewFile, 0, mergeReviewPageSize)}
	matches := 0
	err := comparison.visitPaths(ctx, func(path committedFileChange) bool {
		var label string
		if search != "" {
			label = workingCopyDisplayName(path.path)
			if !strings.Contains(strings.ToLower(label), search) &&
				!(utf8.ValidString(path.path) && strings.Contains(strings.ToLower(path.path), search)) {
				return true
			}
		}
		matches++
		if matches <= offset {
			return true
		}
		if len(result.Files) == mergeReviewPageSize {
			return offset == 0
		}
		if search == "" {
			label = workingCopyDisplayName(path.path)
		}
		result.Files = append(result.Files, &genhighbay.MergeReviewFile{
			File: genhighbay.MergeReviewFileKey(gitPathKey(path.path)),
			Name: label, Change: mergeReviewFileChange(path.status),
		})
		return true
	})
	if err != nil {
		return nil, err
	}
	if offset == 0 {
		result.TotalCount = new(matches)
	} else {
		result.PreviousOffset = new(max(0, offset-mergeReviewPageSize))
	}
	if next := offset + len(result.Files); next < matches {
		result.NextOffset = new(next)
	}
	return result, nil
}

// mergeReviewFileChange describes the name-status code from the exact trees.
func mergeReviewFileChange(status byte) string {
	switch status {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'T':
		return "type_changed"
	default:
		return "modified"
	}
}

// staleMergeReview tells the owner to reopen the only review for the decision.
func staleMergeReview() error {
	return genhighbay.MakeStaleMergeReview(errors.New("The merge comparison changed. Reopen Review changes."))
}

// mergeReviewChangedInput maps expected changes discovered by a read to the
// same stale-review recovery as a mismatched comparison identity.
func mergeReviewChangedInput(ctx context.Context, err error) error {
	if expectedRequestRefusal(err) {
		return staleMergeReview()
	}
	return mergeReviewReadError(ctx, err)
}

// mergeReviewReadError preserves the typed refusals and keeps local paths from
// incidental I/O failures on the span, outside the browser response.
func mergeReviewReadError(ctx context.Context, err error) error {
	if serviceError, ok := requestErrorOwner(err).(goa.GoaErrorNamer); ok {
		switch serviceError.GoaErrorName() {
		case "not_found", "forbidden", "merge_conflict", "detached_head",
			"stale_merge_review", "not_approved", "unavailable", "unprocessable":
			return err
		case "branch_changed":
			return staleMergeReview()
		case "conflict", "no_build", "tests_not_accepted", "not_implemented":
			return genhighbay.MakeNotApproved(err)
		}
	}
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, "read merge comparison")
	return genhighbay.MakeUnavailable(errors.New("Highbay could not read the merge comparison. Reopen Review changes."))
}

// resolveMergeDecision derives all Git and report inputs for an owner action.
// An interrupted or finished write retains its reviewed identity even after
// the destination was advanced by that write.
func (c *ControlPlane) resolveMergeDecision(
	ctx context.Context, changeID, runID string, id genhighbay.MergeReviewID,
) (mergeSelection, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resolve_merge_review")
	defer span.End()
	owner, run, err := c.mergeReviewRun(ctx, runID)
	if err != nil {
		return mergeSelection{}, err
	}
	approval := mergeRunApproval(run)
	if id == "" || approval.ChangeID != changeID {
		return mergeSelection{}, staleMergeReview()
	}
	p := mergeSelection{
		ChangeID: approval.ChangeID, RequestRevision: approval.RequestRevision,
		TargetID: approval.TargetID, RunID: approval.RunID,
		CandidateCommit: approval.CandidateCommit, ReportDigest: approval.ReportDigest, ReviewID: id,
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return mergeSelection{}, mergeReviewReadError(ctx, err)
	}
	for _, build := range state.Finished {
		merge := build.Merge
		if merge != nil && merge.RunID == runID && merge.ReviewID == id && merge.Landing != nil {
			p.TargetBranch, p.approvalRecorded = merge.Landing.Branch, true
			return p, nil
		}
	}
	if state.Current != nil {
		attempt := state.Current.MergeAttempt
		if attempt != nil && attempt.RunID == runID && attempt.ReviewID == id {
			if attempt.Unconfirmed {
				return mergeSelection{}, staleMergeReview()
			}
			p.TargetBranch, p.ExpectedHeadCommit, p.ExpectedTree = attempt.Branch, attempt.BaseCommit, attempt.Tree
			p.approvalRecorded = true
			return p, nil
		}
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	inputs, slot, err := c.selectMergeReview(work, owner, run)
	if err != nil {
		return mergeSelection{}, mergeReviewChangedInput(ctx, err)
	}
	prepared, err := currentMergeReview(work, slot, inputs, id)
	if err != nil {
		return mergeSelection{}, mergeReviewReadError(ctx, err)
	}
	p.TargetBranch, p.ExpectedHeadCommit, p.ExpectedTree = inputs.branch, inputs.base, prepared.Tree
	return p, nil
}
