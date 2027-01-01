// This file implements bound-workspace Story refresh operations: refresh_story
// reads the guide's draft and provenance snapshot, starts or reuses an
// in-memory evaluation per project owner and workspace identity,
// and get_story_refresh reads the current operation state. Every caller acts
// for the owner, so the user, the guide and the builder share one operation.
package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type (
	// refreshedSnapshot contains the immutable facts retained by a succeeded
	// operation. Revision producers save these facts without reading design files.
	refreshedSnapshot struct {
		// files are the exact authored files and module manifests evaluated.
		files map[string]string
		// prepared holds the same authored files with any captured embeds.
		prepared preparedDesignCommit
		// entryDir names the project Goa package used by the evaluation.
		entryDir string
		// designDeps maps each loaded design module to "<version_or_replace>#<sum>".
		designDeps map[string]string
		// stories and architecture are the evaluation's domain and preview facts.
		stories      []designeval.StorySummary
		architecture *savedArchitecture
		// systemEval holds the evaluated 4-layer SystemEvaluation when evaluated.
		systemEval *designeval.SystemEvaluation
		// packagePlan supplies the proposed rules for comparison with committed source.
		packagePlan designeval.ServicePackagePlan
		// pendingImports are proposed findings from byte-identical committed
		// files that the specific consuming request must qualify for review.
		pendingImports []importguard.SourceFinding
		// architectureTarget is the exact scope this revision's comparison used.
		architectureTarget *adoptionTarget
		// preparedArchitecture is computed before a revision takes the card lock.
		preparedArchitecture *preparedProposalArchitecture
		// permission is read from Git before a proposal takes the card lock.
		permission proposalPermission
		// madeFrom is the provenance read alongside that exact evaluated draft.
		madeFrom *madeFromSnapshot
		// listWrite identifies the draft list read alongside the evaluated files.
		listWrite uint64
		// revisions is the saved design order observed when evaluating the draft.
		revisions []draftDesignRevision
		// assignment binds an isolated evaluation to the current request and
		// its admitted operation so only that claim can publish the snapshot.
		assignment *assignedStoryRefreshWitness
	}
	// storyRefreshKey identifies the owner's current Story refresh slot for a
	// verified bound workspace directory identity.
	storyRefreshKey struct {
		// owner is the project owner every caller acts for (Principal.ID).
		owner string
		// workspaceDir is the bound physical workspace path.
		workspaceDir string
		// workspaceDev is the device ID of workspaceDir.
		workspaceDev uint64
		// workspaceIno is the inode number of workspaceDir.
		workspaceIno uint64
		// source selects an explicit editable assignment. The ordinary draft has none.
		source assignedStoryTarget
	}

	// storyEvaluationVersion is what the change list's version covers of the
	// owner's current Story evaluation: enough to change whenever the
	// evaluation starts, finishes or is replaced, so a page waiting on the
	// list reads the evaluation again. All fields are empty when no
	// workspace is bound; State is storyRefreshStateNone when no evaluation
	// has run in this server process.
	storyEvaluationVersion struct {
		// OpID identifies the current operation; a replacement on the same
		// snapshot changes it even when its state and digest do not.
		OpID string `json:"op_id"`
		// State is the operation's state.
		State string `json:"state"`
		// EvalOutcome distinguishes succeeded vs succeeded_with_diagnostics vs failed.
		EvalOutcome string `json:"eval_outcome,omitempty"`
		// SnapshotDigest identifies the evaluated workspace snapshot.
		SnapshotDigest string `json:"snapshot_digest"`
		// Step is the stage of the design check in progress, so a page sees
		// each stage it reaches. A running operation reports its own stage;
		// otherwise a refresh_story call still reading the draft reports
		// reading_draft without making an operation active. It is empty when
		// neither is in progress.
		Step genhighbay.DesignCheckStep `json:"step,omitempty"`
		// DrawingReviews lets the page notice each separate drawing review's
		// evaluation state before its proposal changes.
		DrawingReviews map[string]string `json:"drawing_reviews,omitempty"`
	}

	// storyRefreshOp holds the in-memory state of one Story refresh operation.
	// All reads and mutations after creation occur under ControlPlane.storyRefreshMu.
	storyRefreshOp struct {
		// id is the 32-character lowercase hex operation identifier.
		id string
		// assignedSource and sourceDir identify the particular folder that was read.
		assignedSource os.FileInfo
		sourceDir      string
		// state is storyRefreshStateRunning, storyRefreshStateSucceeded, or
		// storyRefreshStateFailed.
		state string
		// step is the stage the operation has reached. The person sees it only
		// while state is running; it changes under storyRefreshMu.
		step genhighbay.DesignCheckStep
		// evalOutcome records SystemEvaluation.Outcome when 4-layer evaluation ran.
		evalOutcome string
		// snapshotDigest is designeval.SnapshotDigest(files) for the evaluated snapshot.
		snapshotDigest string
		// stories holds the evaluated Story summaries when state is
		// storyRefreshStateSucceeded.
		stories []designeval.StorySummary
		// files are the exact authored files and module manifests supplied for evaluation.
		files map[string]string
		// prepared pins embedded bytes before evaluation starts.
		prepared preparedDesignCommit
		// entryDir is captured with the authored files.
		entryDir string
		// designDeps maps each loaded design module to "<version_or_replace>#<sum>".
		designDeps map[string]string
		// architecture holds the successful evaluation's preview facts.
		architecture *savedArchitecture
		// systemEval retains the evaluated 4-layer SystemEvaluation.
		systemEval *designeval.SystemEvaluation
		// packagePlan is read from the same authorized Goa evaluation.
		packagePlan designeval.ServicePackagePlan
		// pendingImports need the consuming request's committed comparison.
		pendingImports []importguard.SourceFinding
		// listWrite identifies every persisted list change, including take recovery.
		listWrite uint64
		// madeFrom is the immutable list read alongside the evaluated draft.
		madeFrom *madeFromSnapshot
		// revisions preserves the exact earlier designs available at this refresh.
		revisions []draftDesignRevision
		// dropNote remains visible until a revision saves this generation.
		dropNote bool
		// diagnostic holds the failure or timeout projected into Studio and
		// Agreement when the operation has failed.
		diagnostic *genhighbay.StudioDesignDiagnostic
		// callerDetails adds evaluator output or tool guidance only to the
		// refresh result.
		callerDetails string
		// cancel ends this operation's evaluation context when superseded.
		cancel context.CancelFunc
		// done is closed after runStoryRefresh stores this operation's final state.
		done chan struct{}
	}
)

const (
	// storyRefreshStateNone reports that no Story refresh has run yet for the
	// owner and bound workspace in this server process.
	storyRefreshStateNone = "none"
	// storyRefreshStateRunning reports that Story evaluation is in progress.
	storyRefreshStateRunning = "running"
	// storyRefreshStateSucceeded reports that Story evaluation completed.
	storyRefreshStateSucceeded = "succeeded"
	// storyRefreshStateFailed reports that Story evaluation failed or timed out.
	storyRefreshStateFailed = "failed"
	// designAwaitsStart reports that the repository-head design was not run:
	// at first use no saved request's Start covers the checkout
	// (startCoversCheckout).
	designAwaitsStart = "awaiting_start"

	// studioRefreshError identifies a design check that could not finish.
	studioRefreshError = "refresh_error"
	// ordinaryDraftRefreshChanged tells the Architect how to evaluate a draft
	// that has a newer saved Design update.
	ordinaryDraftRefreshChanged = "A Design update was saved after this evaluation read the ordinary draft. " +
		"Call update_draft, correct any reported files, then call refresh_story again."

	// storyRefreshEvaluating marks the action whose compiler may report a
	// more specific failed phase.
	storyRefreshEvaluating = "evaluating the design"
	// storyRefreshResolvingTests marks the action that completes the new test
	// module, whose dependencies can differ from the draft's.
	storyRefreshResolvingTests = "resolving the test module"

	// defaultStoryRefreshTimeout bounds one Story refresh operation in the
	// control plane, sized for a cold module download and compilation.
	defaultStoryRefreshTimeout = 5 * time.Minute
	// defaultStoryRefreshWait bounds how long RefreshStory waits synchronously
	// so warm evaluations return succeeded or failed in a single tool call.
	defaultStoryRefreshWait = 20 * time.Second
)

// RefreshStory reads the guide draft and provenance together, then starts
// or reuses the owner's evaluation without holding the draft lock.
func (c *ControlPlane) RefreshStory(ctx context.Context) (*genhighbay.StoryRefresh, error) {
	return c.refreshStory(ctx, nil)
}

// refreshStory captures the selected input before starting or reusing the
// server-owned evaluator for it.
func (c *ControlPlane) refreshStory(
	ctx context.Context, target assignedStoryTarget,
) (_ *genhighbay.StoryRefresh, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	workspace, gateErr := c.currentDraftWorkspace(ctx)
	if gateErr != nil {
		return nil, gateErr
	}
	wsDir, wsDev, wsIno := workspace.directory, workspace.device, workspace.inode
	key := storyRefreshKey{
		owner:        principal.ID,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
		source:       target,
	}

	// The project shows the check reading the draft while this call prepares
	// it. The count ends when the call starts or reuses an operation, before
	// it waits, or when it returns an error.
	c.storyRefreshMu.Lock()
	c.beginStoryRefreshAdmissionLocked(key)
	c.storyRefreshMu.Unlock()
	admitted := true
	defer func() {
		if admitted {
			c.storyRefreshMu.Lock()
			c.endStoryRefreshAdmissionLocked(key)
			c.storyRefreshMu.Unlock()
		}
	}()
	var capture storySourceSnapshot
	var assignedSource os.FileInfo
	var sourceDir string
	var err error
	if target == nil {
		capture, err = c.readDraftSnapshot(ctx, workspace)
	} else {
		var source *os.Root
		capture, source, err = c.readAssignedStorySnapshot(ctx, key)
		if err == nil {
			defer func() { retErr = errors.Join(retErr, source.Close()) }()
			assignedSource, err = source.Stat(".")
			sourceDir = source.Name()
		}
	}
	if err != nil {
		return nil, err
	}
	files, madeFrom, prepared := capture.files, capture.saved, capture.prepared
	digest := designeval.SnapshotDigest(files)
	if prepared.tree != "" {
		digest = designeval.SnapshotDigest(map[string]string{"tree": prepared.tree, "authored": digest})
	}

	c.workspaceMu.RLock()
	if c.serverCtx.Err() != nil {
		c.workspaceMu.RUnlock()
		return nil, genhighbay.MakeUnavailable(errors.New(
			"the control plane is shutting down and is no longer starting Story refresh operations",
		))
	}
	if c.activeWorkspaceDir != wsDir || c.boundWorkspaceDev != wsDev || c.boundWorkspaceIno != wsIno {
		c.workspaceMu.RUnlock()
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"bound workspace changed while reading the module snapshot; reopen the project and refresh the draft again",
		))
	}

	// Keep the saved-revision check and operation installation in the same
	// card-read interval. A concurrent save clears an already-installed note.
	c.mu.RLock()
	var showDropNote bool
	var order []draftDesignRevision
	if target == nil {
		showDropNote, err = c.draftDropNote(madeFrom.Start)
		if err == nil {
			order, err = c.draftRevisionOrder(ctx, principal.ID, madeFrom)
		}
	} else {
		order, err = c.assignedStoryOrder(ctx, key, assignedSource)
	}
	if err != nil {
		c.mu.RUnlock()
		c.workspaceMu.RUnlock()
		return nil, err
	}
	c.storyRefreshMu.Lock()
	if target == nil && c.ordinaryStoryRefreshInvalidated(madeFrom.Write) {
		c.storyRefreshMu.Unlock()
		c.mu.RUnlock()
		c.workspaceMu.RUnlock()
		return nil, genhighbay.MakeConflict(errors.New(ordinaryDraftRefreshChanged))
	}
	current := c.storyRefreshes[key]
	if current != nil && current.matchesDraft(digest, madeFrom) &&
		(assignedSource == nil || os.SameFile(assignedSource, current.assignedSource)) &&
		slices.Equal(current.revisions, order) &&
		(current.state == storyRefreshStateRunning || current.state == storyRefreshStateSucceeded) {
		state := current.state
		c.endStoryRefreshAdmissionLocked(key)
		admitted = false
		c.storyRefreshMu.Unlock()
		c.mu.RUnlock()
		c.workspaceMu.RUnlock()
		if state == storyRefreshStateRunning {
			return c.waitStoryRefresh(ctx, key, current)
		}
		return c.readStoryRefreshResult(key, current)
	}

	opID, err := newStoryRefreshOpID()
	if err != nil {
		c.storyRefreshMu.Unlock()
		c.mu.RUnlock()
		c.workspaceMu.RUnlock()
		return nil, err
	}
	evalCtx, cancel := c.storyRefreshDeadline(c.serverCtx)
	snapshot := madeFrom.snapshot()
	op := &storyRefreshOp{
		id:             opID,
		assignedSource: assignedSource,
		sourceDir:      sourceDir,
		state:          storyRefreshStateRunning,
		step:           designCheckReadingDraft,
		snapshotDigest: digest,
		cancel:         cancel,
		done:           make(chan struct{}),
		files:          files,
		prepared:       prepared,
		entryDir:       capture.entryDir,
		madeFrom:       &snapshot,
		revisions:      order,
		listWrite:      madeFrom.Write,
		dropNote:       showDropNote,
	}
	if c.storyRefreshes == nil {
		c.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	c.storyRefreshes[key] = op
	c.endStoryRefreshAdmissionLocked(key)
	admitted = false
	var prevCancel context.CancelFunc
	if current != nil {
		prevCancel = current.cancel
	}
	c.work.begin(storyRefreshWork)
	c.storyRefreshMu.Unlock()
	c.mu.RUnlock()
	c.workspaceMu.RUnlock()

	if prevCancel != nil {
		prevCancel()
	}
	go c.runStoryRefresh(evalCtx, cancel, defaultStoryRefreshTimeout, key, op, capture.drawingReview)
	return c.waitStoryRefresh(ctx, key, op)
}

// waitStoryRefresh waits briefly for op to settle so fast evaluations finish in
// one tool call, returning op's latest observed state without canceling eval.
func (c *ControlPlane) waitStoryRefresh(
	ctx context.Context, key storyRefreshKey, op *storyRefreshOp,
) (*genhighbay.StoryRefresh, error) {
	wait := c.storyRefreshWait
	if wait == 0 {
		wait = defaultStoryRefreshWait
	}
	if wait > 0 && op.done != nil {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-op.done:
		case <-timer.C:
		case <-ctx.Done():
		case <-c.serverCtx.Done():
		}
	}
	return c.readStoryRefreshResult(key, op)
}

// GetStoryRefresh returns the owner's current in-memory Story refresh
// operation for the bound workspace, or state "none" when none has run.
func (c *ControlPlane) GetStoryRefresh(ctx context.Context) (*genhighbay.StoryRefresh, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	key := storyRefreshKey{
		owner:        principal.ID,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	return c.readStoryRefreshResult(key, nil)
}

// storyEvaluation returns what the change list's version covers of owner's
// current Story evaluation for the bound workspace, together with whether the
// operation matches the current draft provenance read alongside the list. It
// reads the ordinary draft and its separate drawing reviews together,
// without starting anything.
func (c *ControlPlane) storyEvaluation(
	owner string, provenance madeFromRecord, madeFromFound bool,
) (storyEvaluationVersion, bool) {
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	key := storyRefreshKey{owner: owner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	version := storyEvaluationVersion{State: storyRefreshStateNone}
	for candidate, review := range c.storyRefreshes {
		target, scoped := candidate.source.(drawingReviewRefreshTarget)
		if !scoped || candidate.owner != owner || candidate.workspaceDir != wsDir ||
			candidate.workspaceDev != wsDev || candidate.workspaceIno != wsIno {
			continue
		}
		if version.DrawingReviews == nil {
			version.DrawingReviews = make(map[string]string)
		}
		version.DrawingReviews[string(target)] = review.state
	}
	reading := c.storyRefreshAdmissions[key] > 0
	op := c.storyRefreshes[key]
	if op == nil {
		if reading {
			version.Step = designCheckReadingDraft
		}
		return version, false
	}
	version.OpID = op.id
	version.State = op.state
	version.EvalOutcome = op.evalOutcome
	version.SnapshotDigest = op.snapshotDigest
	switch {
	case op.state == storyRefreshStateRunning:
		version.Step = op.step
	case reading:
		version.Step = designCheckReadingDraft
	}
	return version, op.matchesProvenance(provenance, madeFromFound)
}

// runStoryRefresh executes one design evaluation for op on a
// server-owned context and publishes its result only if the server is still
// running and op is still the current operation for key.
func (c *ControlPlane) runStoryRefresh(
	evalCtx context.Context,
	cancel context.CancelFunc,
	timeout time.Duration,
	key storyRefreshKey,
	op *storyRefreshOp,
	drawingReview bool,
) {
	defer c.work.finish(storyRefreshWork)
	defer close(op.done)
	defer cancel()

	spanCtx, span := c.tracer("highbay/controlplane").Start(evalCtx, "highbay.controlplane.run_story_refresh")
	defer span.End()

	started := time.Now()
	authored, manifests := splitAuthoredAndManifests(op.files, op.entryDir)
	var repo, prefix string
	var sysEval *designeval.SystemEvaluation
	var packagePlan designeval.ServicePackagePlan
	var err error
	action := "opening the project commit"
	commit := op.madeFrom.projectCommit()
	if commit != "" {
		repo, prefix, _, err = currentProjectCommit(spanCtx, key.workspaceDir)
	}
	if err == nil {
		action = storyRefreshEvaluating
		progress := func(step designeval.SystemStep) {
			switch step {
			case designeval.SystemStepCompiling:
				c.enterDesignCheckStep(key, op, designCheckCompiling)
			case designeval.SystemStepGenerating:
				c.enterDesignCheckStep(key, op, designCheckGenerating)
			}
		}
		snapshot := designeval.SystemSnapshot{
			Authored: authored, Manifests: manifests, EntryDir: op.entryDir, Progress: progress,
		}
		if commit == "" || drawingReview {
			sysEval, err = c.evaluateSystemAt(spanCtx, repo, prefix, commit, op.prepared.commit, snapshot)
		} else {
			sysEval, packagePlan, err = c.evaluateSystemPackagePlanAt(spanCtx, repo, prefix, commit, op.prepared.commit, snapshot)
		}
	}
	var imports storyDesignImports
	if err == nil && sysEval.Outcome != designeval.OutcomeFailed && sysEval.ModelJSON != "" &&
		len(sysEval.ServicePackages) > 0 {
		action = "resolving service locations"
		c.enterDesignCheckStep(key, op, designCheckFindingServiceCode)
		err = c.resolveProposalServices(spanCtx, repo, prefix, commit, op.entryDir, sysEval)
		// A missing placement already blocks Agreement. Wait until all service
		// roots are known before deciding whether a package is outside them.
		if err == nil && commit != "" && len(sysEval.ServiceLocations) == len(sysEval.ServicePackages) {
			action = "checking service design imports"
			c.enterDesignCheckStep(key, op, designCheckFinishing)
			layout := sourceLayout(op.entryDir, packagePlan, sysEval.ServiceLocations)
			imports, err = c.checkStoryDesignImports(
				spanCtx, repo, prefix, commit, op.entryDir, authored, manifests["go.mod"],
				sysEval.ServiceLocations, layout,
			)
		}
	}
	prepared := op.prepared
	if err == nil && imports.diagnostic == "" && sysEval.Outcome != designeval.OutcomeFailed {
		action = storyRefreshResolvingTests
		c.enterDesignCheckStep(key, op, designCheckFinishing)
		prepared, err = c.resolveDraftSuiteAt(spanCtx, repo, prefix, commit, prepared, authored, manifests, op.entryDir, sysEval)
	}
	durationMS := time.Since(started).Milliseconds()
	frame := "frame_2"
	if sysEval != nil && sysEval.ModelJSON == "" && len(sysEval.ServiceContracts) == 0 {
		frame = "frame_1"
	}
	span.SetAttributes(
		attribute.String("highbay.refresh.frame", frame),
		attribute.Int64("highbay.refresh.duration_ms", durationMS),
	)
	timedOut := errors.Is(context.Cause(evalCtx), context.DeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded)

	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	current := c.serverCtx.Err() == nil && c.storyRefreshes[key] == op
	if current && err == nil && evalCtx.Err() != nil {
		err = context.Cause(evalCtx)
		timedOut = timedOut || errors.Is(err, context.DeadlineExceeded)
		if imports.diagnostic == "" {
			action = "finishing the refresh"
		}
	}
	var sourceFailure *proposalSourceError
	if err != nil && !errors.Is(err, context.Canceled) {
		// Use bounded exception text. Go and Git errors can include host
		// configuration and paths that an operation span may export.
		var evidence []attribute.KeyValue
		if errors.As(err, &sourceFailure) {
			evidence = append(evidence, attribute.String("highbay.refresh.cause", sourceFailure.kind))
		}
		span.RecordError(errors.New("Story refresh failed while "+action), trace.WithAttributes(evidence...))
		span.SetStatus(codes.Error, action)
	}
	if !current {
		return
	}
	op.cancel = nil
	op.systemEval = sysEval
	op.packagePlan = packagePlan
	if err != nil || imports.diagnostic != "" || sysEval.Outcome == designeval.OutcomeFailed {
		op.state = storyRefreshStateFailed
		op.evalOutcome = designeval.OutcomeFailed
		op.stories = nil
		switch {
		case timedOut && imports.diagnostic != "":
			op.diagnostic, _ = storyRefreshDiagnostic(err, action, timeout, true, key.source)
		case imports.diagnostic != "":
			op.diagnostic = &genhighbay.StudioDesignDiagnostic{
				Code: studioRefreshError, Message: imports.diagnostic + " " + storyRefreshRecovery(key.source),
			}
			op.callerDetails = imports.details
		case err != nil:
			op.diagnostic, op.callerDetails = storyRefreshDiagnostic(err, action, timeout, timedOut, key.source)
			if sourceFailure != nil && !timedOut {
				op.callerDetails += " " + storyRefreshRecovery(key.source)
			}
		default:
			op.diagnostic = firstSystemFailure(sysEval)
		}
		return
	}
	op.state = storyRefreshStateSucceeded
	op.pendingImports = imports.pending
	op.prepared = prepared
	op.evalOutcome = sysEval.Outcome
	op.designDeps = maps.Clone(sysEval.DesignDeps)
	res := sysEval.Result
	op.stories = cloneStorySummaries(res.Stories)
	op.architecture = architectureFromEvaluation(op.snapshotDigest, sysEval)
}

// retireOrdinaryDraftRefreshes closes the ordinary evaluations of this draft.
// The cutoff also covers readers preparing an operation and callers that have
// already selected one. The caller holds the workspace, draft and card locks.
func (c *ControlPlane) retireOrdinaryDraftRefreshes(write uint64) {
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	c.ordinaryDraftHandoffWrite = write
	c.retireStoryRefreshesLocked(func(key storyRefreshKey) bool {
		return key.source == nil && key.workspaceDir == c.activeWorkspaceDir &&
			key.workspaceDev == c.boundWorkspaceDev && key.workspaceIno == c.boundWorkspaceIno
	})
}

// ordinaryStoryRefreshInvalidated checks whether an ordinary draft input was
// read before the latest saved assignment's handoff. The draft write number
// advances for other reasons too. The caller holds storyRefreshMu.
func (c *ControlPlane) ordinaryStoryRefreshInvalidated(write uint64) bool {
	return write < c.ordinaryDraftHandoffWrite
}

// retireStoryRefreshesLocked releases selected operation slots before canceling
// their work so late results cannot replace a current operation.
func (c *ControlPlane) retireStoryRefreshesLocked(owns func(storyRefreshKey) bool) {
	for key, op := range c.storyRefreshes {
		if owns(key) {
			delete(c.storyRefreshes, key)
			if op.cancel != nil {
				op.cancel()
			}
		}
	}
}

// closeStoryRefreshes waits for all admitted Story refresh evaluations to
// finish after c.cancelServer() and removes any interrupted running entries so
// shutdown never leaves an operation running or publishes after Close.
func (c *ControlPlane) closeStoryRefreshes() {
	c.work.wait(storyRefreshWork)
	c.storyRefreshMu.Lock()
	for k, op := range c.storyRefreshes {
		if op.state == storyRefreshStateRunning {
			delete(c.storyRefreshes, k)
		}
	}
	c.storyRefreshMu.Unlock()
}

// adoptStoryRefresh selects the owner's succeeded operation for the bound
// workspace identity. It reads no file: later draft/project edits cannot change
// the snapshot the guide selected. The producer checks Drop again under draftMu
// at the actual card-save boundary.
func (c *ControlPlane) adoptStoryRefresh(
	principal Principal,
	rawOpID string,
) (refreshedSnapshot, error) {
	return c.adoptStoryRefreshFrom(principal, rawOpID, nil)
}

// adoptStoryRefreshFrom reads the succeeded operation for an exact source.
// A request never adopts the ordinary workspace refresh or another claim.
func (c *ControlPlane) adoptStoryRefreshFrom(
	principal Principal, rawOpID string, target assignedStoryTarget,
) (refreshedSnapshot, error) {
	opID := strings.TrimSpace(rawOpID)
	tool := "refresh_story"
	operation := "Story refresh operation for this project and workspace"
	switch target.(type) {
	case designUpdateRefreshTarget:
		tool = "refresh_design_update"
		operation = "evaluation of this Design update assignment"
	case drawingReviewRefreshTarget:
		tool = "refresh_drawing_review"
		operation = "evaluation of this drawing review"
	}
	if opID == "" {
		return refreshedSnapshot{}, genhighbay.MakeUnprocessable(fmt.Errorf(
			"story_refresh_op_id must name a succeeded %s operation; call %s and pass its op_id", tool, tool,
		))
	}
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	key := storyRefreshKey{
		owner:        principal.ID,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
		source:       target,
	}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	op := c.storyRefreshes[key]
	if c.activeWorkspaceDir != wsDir || c.boundWorkspaceDev != wsDev ||
		c.boundWorkspaceIno != wsIno || op == nil || op.id != opID {
		return refreshedSnapshot{}, genhighbay.MakeUnprocessable(fmt.Errorf(
			"story_refresh_op_id %q is not the current %s; call %s and pass the latest succeeded op_id",
			opID, operation, tool,
		))
	}
	if op.state != storyRefreshStateSucceeded {
		if target != nil {
			return refreshedSnapshot{}, genhighbay.MakeUnprocessable(fmt.Errorf(
				"story_refresh_op_id %q has state %q; call %s for the current assignment",
				opID, op.state, tool,
			))
		}
		return refreshedSnapshot{}, genhighbay.MakeUnprocessable(fmt.Errorf(
			"story_refresh_op_id %q has state %q, not succeeded; wait for get_story_refresh to report succeeded or call refresh_story again",
			opID, op.state,
		))
	}
	result := refreshedSnapshot{
		files:          op.files,
		prepared:       op.prepared,
		entryDir:       op.entryDir,
		designDeps:     maps.Clone(op.designDeps),
		stories:        cloneStorySummaries(op.stories),
		architecture:   op.architecture,
		systemEval:     op.systemEval,
		packagePlan:    op.packagePlan,
		pendingImports: op.pendingImports,
		madeFrom:       cloneMadeFromSnapshot(op.madeFrom),
		listWrite:      op.listWrite,
		revisions:      slices.Clone(op.revisions),
	}
	if target != nil {
		result.assignment = &assignedStoryRefreshWitness{key: key, opID: opID, source: op.assignedSource}
	}
	return result, nil
}

// splitAuthoredAndManifests separates ReadDraft's combined snapshot into
// authored 4-layer files and root Go module manifests.
func splitAuthoredAndManifests(files map[string]string, entryDir string) (authored, manifests map[string]string) {
	authored = make(map[string]string)
	manifests = make(map[string]string, 2)
	for rel, content := range files {
		switch {
		case rel == "go.mod" || rel == "go.sum":
			manifests[rel] = content
		case validScopedProvenancePath(rel, entryDir):
			authored[rel] = content
		}
	}
	return authored, manifests
}

// firstSystemFailure reports a failed draft's first actionable diagnostic.
// Service specification requirements need the saved proposal's comparison.
func firstSystemFailure(sysEval *designeval.SystemEvaluation) *genhighbay.StudioDesignDiagnostic {
	for _, d := range sysEval.Diagnostics {
		if isDraftRefreshDiagnostic(d) && strings.TrimSpace(d.Message) != "" {
			return d
		}
	}
	return &genhighbay.StudioDesignDiagnostic{Code: studioRefreshError, Message: "System design evaluation failed. Check the design again after resolving the problem."}
}

// isDraftRefreshDiagnostic selects facts about the unbound draft itself.
// Agreement decides which service specifications this particular change needs.
func isDraftRefreshDiagnostic(d *genhighbay.StudioDesignDiagnostic) bool {
	return d != nil && !isServiceSpecificationDiagnostic(d)
}

// requireRefreshForModule keeps pre-initialization intent available but never
// invents a snapshot for an initialized module. Only go.mod's existence is read.
func (c *ControlPlane) requireRefreshForModule() error {
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	_, root, err := openModuleRootWithIdentity(wsDir, wsDev, wsIno)
	if err != nil {
		return err
	}
	_, statErr := root.Lstat("go.mod")
	if err := root.Close(); err != nil {
		return err
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		return nil
	}
	if statErr != nil {
		return genhighbay.MakeUnprocessable(statErr)
	}
	return genhighbay.MakeUnprocessable(errors.New(
		"story_refresh_op_id is required for a Go module; call refresh_story, wait for succeeded, and pass its op_id",
	))
}

// draftDropNote checks once when a refresh is installed, so restarting the
// server does not restore a note already resolved by a saved revision. c.mu is
// held before storyRefreshMu, as it is when the change list reads evaluation.
func (c *ControlPlane) draftDropNote(start madeFromStart) (bool, error) {
	if start.Dropped == nil {
		return false, nil
	}
	records, err := c.cards.all()
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if record.madeFrom != nil && record.madeFrom.Start.Write == start.Write {
			return false, nil
		}
		if record.proposed != nil && record.proposed.madeFrom != nil && record.proposed.madeFrom.Start.Write == start.Write {
			return false, nil
		}
	}
	return true, nil
}

// suppressDraftDropNote runs after a card/proposal save while c.mu is held.
// It changes presentation only; the operation's immutable provenance survives.
func (c *ControlPlane) suppressDraftDropNote(saved *madeFromSnapshot) {
	if saved == nil {
		return
	}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	for _, op := range c.storyRefreshes {
		if op.madeFrom != nil && op.madeFrom.Start.Write == saved.Start.Write {
			op.dropNote = false
		}
	}
}

// matchesDraft compares both input owners; a take/recovery list write invalidates
// reuse even if it left the canonical draft and immutable history unchanged.
// storyRefreshMu protects op while callers compare it.
func (op *storyRefreshOp) matchesDraft(digest string, list madeFromRecord) bool {
	return op.snapshotDigest == digest && op.matchesProvenance(list, true)
}

// matchesProvenance reports whether op evaluated the same draft provenance
// snapshot and list write count currently saved in made-from.json (or had no
// saved provenance when made-from.json is absent).
func (op *storyRefreshOp) matchesProvenance(list madeFromRecord, found bool) bool {
	if !found {
		return op.madeFrom == nil && op.listWrite == 0
	}
	expected := list.snapshot()
	return op.listWrite == list.Write && reflect.DeepEqual(op.madeFrom, &expected)
}

// storyRefreshDeadline bounds one Story refresh evaluation.
func (c *ControlPlane) storyRefreshDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	withTimeout := c.storyRefreshWithTimeout
	if withTimeout == nil {
		withTimeout = context.WithTimeout
	}
	return withTimeout(ctx, defaultStoryRefreshTimeout)
}

// storyRefreshResultFromOp projects op (or nil when no refresh has run) into a
// fresh genhighbay.StoryRefresh. ControlPlane.storyRefreshMu must be held.
func storyRefreshResultFromOp(op *storyRefreshOp, folder string) *genhighbay.StoryRefresh {
	folder = filepath.Join(folder, draftFolderName)
	if op == nil {
		return &genhighbay.StoryRefresh{
			State:             storyRefreshStateNone,
			DraftFolder:       folder,
			Stories:           []*genhighbay.StorySummary{},
			Diagnostics:       []*genhighbay.StudioDesignDiagnostic{},
			ServicePlacements: []*genhighbay.ServicePlacement{},
			Decisions:         []*genhighbay.DraftDecision{},
			DecisionRemovals:  []*genhighbay.DecisionRemoval{},
			Message:           "No Story refresh has run for this workspace yet; call refresh_story to evaluate the draft design.",
		}
	}
	id := op.id
	digest := op.snapshotDigest
	res := &genhighbay.StoryRefresh{
		OpID:              &id,
		DraftFolder:       folder,
		State:             op.state,
		SnapshotDigest:    &digest,
		Stories:           []*genhighbay.StorySummary{},
		Diagnostics:       []*genhighbay.StudioDesignDiagnostic{},
		ServicePlacements: []*genhighbay.ServicePlacement{},
		Decisions:         []*genhighbay.DraftDecision{},
		DecisionRemovals:  []*genhighbay.DecisionRemoval{},
	}
	if op.evalOutcome != "" {
		outcome := op.evalOutcome
		res.EvalOutcome = &outcome
	}
	if op.systemEval != nil {
		for _, diagnostic := range op.systemEval.Diagnostics {
			if isDraftRefreshDiagnostic(diagnostic) {
				res.Diagnostics = append(res.Diagnostics, diagnostic)
			}
		}
	}
	switch op.state {
	case storyRefreshStateRunning:
		res.Message = fmt.Sprintf(
			"Story refresh %s is running for workspace snapshot %s; call get_story_refresh to check its result.",
			op.id, op.snapshotDigest,
		)
	case storyRefreshStateSucceeded:
		if len(res.Diagnostics) == 0 {
			res.EvalOutcome = new(designeval.OutcomeSucceeded)
		}
		if op.systemEval != nil {
			res.ServicePlacements = servicePlacements(op.systemEval, slices.Sorted(maps.Keys(op.systemEval.ServiceLocations)))
		}
		res.Stories = storySummaryItems(op.stories)
		if len(res.Stories) == 0 {
			res.Message = fmt.Sprintf(
				"Story refresh %s succeeded for workspace snapshot %s: the design declares no Stories.",
				op.id, op.snapshotDigest,
			)
		} else {
			res.Message = fmt.Sprintf(
				"Story refresh %s succeeded for workspace snapshot %s: %d Story declaration(s).",
				op.id, op.snapshotDigest, len(res.Stories),
			)
		}
		if len(res.Diagnostics) > 0 {
			res.Message += fmt.Sprintf(" %d system design diagnostic(s) reported in diagnostics.", len(res.Diagnostics))
		}
		if len(op.pendingImports) > 0 {
			res.Message += " Some imports are unchanged from the repository but require review under the new service ownership."
		}
		res.Message += " Save this evaluation with the Change Card. Open the saved revision to see any missing specifications required for Agreement."
	case storyRefreshStateFailed:
		diag := op.diagnostic.Message + op.callerDetails
		res.Diagnostic = &diag
		res.Message = fmt.Sprintf(
			"Story refresh %s failed for workspace snapshot %s.",
			op.id, op.snapshotDigest,
		)
	}
	if op.dropNote {
		res.Message += fmt.Sprintf(" Highbay made this draft again from the project folder when the user dropped change %s; edits made before then are gone.", op.madeFrom.Start.Dropped.ChangeID)
	}
	return res
}

// readStoryRefreshResult reads the chosen operation, or the current operation
// when op is nil. The assessment compares the evaluated draft with the exact
// saved revisions in the operation's draft history.
func (c *ControlPlane) readStoryRefreshResult(
	key storyRefreshKey, op *storyRefreshOp,
) (*genhighbay.StoryRefresh, error) {
	c.storyRefreshMu.Lock()
	if key.source == nil && op != nil && c.ordinaryStoryRefreshInvalidated(op.listWrite) {
		c.storyRefreshMu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New(ordinaryDraftRefreshChanged))
	}
	if key.source != nil && c.storyRefreshes[key] != op {
		c.storyRefreshMu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("the assigned design evaluation was closed or replaced"))
	}
	if op == nil {
		op = c.storyRefreshes[key]
	}
	result := storyRefreshResultFromOp(op, key.workspaceDir)
	if op != nil && key.source != nil {
		result.DraftFolder = op.sourceDir
	}
	var revisions []draftDesignRevision
	var evaluation *designeval.SystemEvaluation
	if op != nil && op.state == storyRefreshStateSucceeded && op.systemEval != nil {
		revisions, evaluation = op.revisions, op.systemEval
	}
	c.storyRefreshMu.Unlock()
	if evaluation == nil {
		return result, nil
	}

	c.mu.RLock()
	defer c.mu.RUnlock()
	basis, err := c.readDecisionBasis(key.owner, precedingChangeRevisions(revisions, ""), true)
	if err != nil {
		return nil, err
	}
	assessment := basis.assessDecisions("", workflowOf(evaluation), nil)
	for _, decision := range evaluation.Decisions {
		result.Decisions = append(result.Decisions, &genhighbay.DraftDecision{
			Key:        decision.Key,
			Assessment: &genhighbay.DecisionAssessment{Standing: assessment.standing[decision.Key]},
		})
	}
	result.DecisionRemovals = nonNilSlice(assessment.removals)
	return result, nil
}

// storyRefreshDiagnostic gives Studio and Agreement the failure and a safe
// remedy. Every reader of the refresh status also receives the evaluator's
// additional detail, with next steps for source.
func storyRefreshDiagnostic(
	err error, action string, timeout time.Duration, timedOut bool, source assignedStoryTarget,
) (*genhighbay.StudioDesignDiagnostic, string) {
	message := "Story refresh failed"
	var remedy, details string
	switch action {
	case storyRefreshEvaluating:
		message = "Story evaluation failed"
		action, remedy, details = designeval.EvaluationDiagnostic(err)
	case storyRefreshResolvingTests:
		_, remedy, details = designeval.EvaluationDiagnostic(err)
		details += draftSuiteVersionAdvice(err, source)
	}
	var sourceFailure *proposalSourceError
	if errors.As(err, &sourceFailure) {
		remedy = sourceFailure.recovery()
	}
	if timedOut {
		message = fmt.Sprintf("Story refresh timed out after %s", timeout)
		remedy = " Check the design again."
	}
	if stuck, unconfirmed := stopUnconfirmed(err, "refresh"); unconfirmed {
		remedy = " " + stuck
	}
	return studioFailedDesignAction(message, action, remedy), details
}

// storyRefreshRecovery names the refresh the Architect can repeat on the
// same source. Only the ordinary project draft can be remade with update_draft.
func storyRefreshRecovery(source assignedStoryTarget) string {
	switch source.(type) {
	case drawingReviewRefreshTarget:
		return "Keep the drawing review on its starting checkout, then call refresh_drawing_review again."
	case designUpdateRefreshTarget:
		return "Use the current assigned source, then call refresh_design_update again."
	default:
		return "If the project commit changed, call update_draft. Then call refresh_story again."
	}
}

// studioFailedDesignAction presents the failed phase and known remedy without
// exposing command output to readers of the Studio snapshot.
func studioFailedDesignAction(summary, action, remedy string) *genhighbay.StudioDesignDiagnostic {
	if remedy == "" {
		remedy = " Check the design again after resolving the problem."
	}
	return &genhighbay.StudioDesignDiagnostic{Code: studioRefreshError, Message: summary + " while " + action + "." + remedy}
}

// newStoryRefreshOpID returns a 32-character lowercase hex identifier.
func newStoryRefreshOpID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate story refresh operation id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}
