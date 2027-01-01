// This file builds 4-layer System Studio snapshots (GetStudioSnapshot) for
// committed repository HEAD and for Change Card revisions (in force or proposed),
// merging diagram layouts and retaining the last valid twin when a draft refresh fails.
package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/scanner"
	"maps"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// studioRevisionSelection describes the revision chosen from one loaded Change Card.
type studioRevisionSelection struct {
	// revision holds the chosen design and its exact source commit.
	revision storedRevision
	// subjectKind says whether the design is proposed or agreed.
	subjectKind string
	// isLatest admits live refresh status for this selection.
	isLatest bool
	// adopting selects a waiting proposal's comparison.
	adopting bool
	// historical selects the saved layout and review for an archived revision.
	historical bool
	// waiver selects frozen evidence when the Skeptic inspects a waived occurrence.
	waiver *savedEarlyAgreementReview
}

// studioDesign is the owner read shared by the browser and the evidence tools.
// The browser adds its diagram views. Agents page the evaluated evidence.
type studioDesign struct {
	snapshot     *genhighbay.StudioSnapshot
	evaluation   *designeval.SystemEvaluation
	architecture *savedArchitecture
	// reviewID binds evidence references to a single assigned occurrence.
	reviewID string
	// attemptedReview identifies the current owed review whose launch resolved.
	attemptedReview *genhighbay.ReviewID
	// changeLayout reads the saved or workspace-backed layout only for the browser.
	changeLayout func(context.Context) (string, error)
}

// GetStudioSnapshot returns the 4-layer System Studio snapshot for repository
// HEAD (when p.ChangeID is nil) or for an owned Change Card revision.
func (c *ControlPlane) GetStudioSnapshot(
	ctx context.Context,
	p *genhighbay.GetStudioSnapshotPayload,
) (*genhighbay.StudioSnapshot, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if p != nil && p.ChangeID == nil && p.RequestRevision != nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("reading request_revision requires change_id"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_studio_snapshot")
	defer span.End()

	var design *studioDesign
	var err error
	if p == nil || p.ChangeID == nil {
		span.SetAttributes(attribute.String("highbay.studio.subject_kind", "repository_head"))
		design, err = c.studioRepositoryHeadSnapshot(ctx, principal, nil)
	} else {
		span.SetAttributes(attribute.String("highbay.change_id", *p.ChangeID))
		design, err = c.studioChangeCardSnapshot(ctx, principal, p, nil)
	}
	if err != nil {
		return nil, err
	}
	if design.attemptedReview != nil && principal.Kind == CallerUser &&
		c.team.Service != nil && c.team.Owner == principal.ID {
		team, err := c.team.Service.ReadTeam(ctx)
		if err != nil {
			return nil, err
		}
		design.snapshot.ReviewRecovery = reviewRecovery(design.attemptedReview, team)
	}
	if design.changeLayout != nil {
		design.snapshot.LayoutJSON, err = design.changeLayout(ctx)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read Model layout")
			return nil, err
		}
	}
	if err := designeval.PopulateStudioDiagramViews(design.snapshot); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "prepare Model views")
		return nil, err
	}
	return design.snapshot, nil
}

// buildStudioSnapshotFromEval constructs a complete StudioSnapshot with
// non-nil required slices and maps from an optional SystemEvaluation.
func buildStudioSnapshotFromEval(
	subjectKind string,
	sysEval *designeval.SystemEvaluation,
	refreshState string,
	stale bool,
	extraDiags []*genhighbay.StudioDesignDiagnostic,
	layoutJSON string,
	skepticStatus string,
	skepticFindings []*genhighbay.SkepticFinding,
	decisionAnswers []*genhighbay.DecisionAnswerState,
	assessment *revisionDecisionAssessment,
	fallbackDocs *genhighbay.StudioDesignDocs,
) *genhighbay.StudioSnapshot {
	res := &genhighbay.StudioSnapshot{
		SubjectKind:        subjectKind,
		BasedOn:            []*genhighbay.EarlierRequest{},
		AgreedPredecessors: []*genhighbay.BuildAgreement{},
		HeadVerified:       false,
		RefreshState:       refreshState,
		Stale:              stale,
		Diagnostics:        []*genhighbay.StudioDesignDiagnostic{},
		ModelJSON:          "",
		LayoutJSON:         cmp.Or(layoutJSON, "{}"),
		Areas:              []*genhighbay.StudioArea{},
		Flows:              []*genhighbay.StudioFlow{},
		Decisions:          []*genhighbay.RevisionDecision{},
		DecisionRemovals:   []*genhighbay.DecisionRemoval{},
		DecisionAnswers:    nonNilSlice(cloneDecisionAnswers(decisionAnswers)),
		SkepticStatus:      cmp.Or(skepticStatus, skepticStatusDidNotRun),
		SkepticFindings:    nonNilSlice(cloneSkepticFindings(skepticFindings)),
		DefectsToRecheck:   []string{},
		TraceTicks:         []*genhighbay.TraceTick{},
		ServiceContracts:   []*genhighbay.StudioServiceContract{},
		ToolUsage:          []*genhighbay.StudioToolUsage{},
		NewServiceCode:     []*genhighbay.ServicePlacement{},
		PulseStreams:       []*genhighbay.StudioPulseStream{},
		PulsePools:         []*genhighbay.StudioPulsePool{},
		DesignDocs:         emptyStudioDesignDocs(),
		ComparedWith:       "none",
		Changes:            []*genhighbay.StudioChange{},
	}
	if fallbackDocs != nil {
		res.DesignDocs = fallbackDocs
	}
	if len(extraDiags) > 0 {
		res.Diagnostics = append(res.Diagnostics, extraDiags...)
	}
	var authoredDecisions []*genhighbay.StudioDecision
	if assessment == nil {
		assessment = &revisionDecisionAssessment{}
	}
	if sysEval != nil {
		res.ModelJSON = sysEval.ModelJSON
		res.Areas = nonNilSlice(sysEval.Areas)
		res.Flows = nonNilSlice(sysEval.Flows)
		authoredDecisions = sysEval.Decisions
		res.Decisions = studioSnapshotDecisions(authoredDecisions, *assessment)
		res.DecisionRemovals = nonNilSlice(assessment.removals)
		res.TraceTicks = nonNilSlice(sysEval.TraceTicks)
		res.ServiceContracts = nonNilSlice(sysEval.ServiceContracts)
		res.ToolUsage = studioToolUsage(res)
		if subjectKind == "proposal" {
			res.NewServiceCode = servicePlacements(sysEval, sysEval.NewServiceCode)
		}
		res.PulseStreams = nonNilSlice(sysEval.PulseStreams)
		res.PulsePools = nonNilSlice(sysEval.PulsePools)
		res.Diagnostics = append(res.Diagnostics, sysEval.Diagnostics...)
	}
	linkSkepticFindingsToDecisions(res.SkepticFindings, authoredDecisions)
	return res
}

// emptyStudioDesignDocs returns an initialized empty StudioDesignDocs.
func emptyStudioDesignDocs() *genhighbay.StudioDesignDocs {
	return &genhighbay.StudioDesignDocs{
		Files:           []string{},
		HasModularIndex: false,
		ServiceDocs:     map[string]string{},
		DecisionDocs:    map[string]string{},
		Refs:            []*genhighbay.StudioDesignDocRef{},
		MarkdownFiles:   map[string]string{},
		SourceFiles:     map[string]string{},
	}
}

// studioDesignDocsFromAuthored serves the Markdown and Go source that belongs
// to this snapshot. The evaluated inventory already records its parsed links.
func studioDesignDocsFromAuthored(
	authored map[string]string, evaluation *designeval.SystemEvaluation,
) *genhighbay.StudioDesignDocs {
	out := emptyStudioDesignDocs()
	if len(authored) == 0 {
		return out
	}
	mdFiles := make(map[string]string)
	for path, content := range authored {
		if strings.HasSuffix(path, ".md") {
			mdFiles[path] = content
		} else if strings.HasSuffix(path, ".go") {
			out.SourceFiles[path] = content
		}
	}
	if len(mdFiles) == 0 {
		return out
	}
	var parsed *designdoc.ParsedDocs
	if evaluation != nil {
		parsed = evaluation.ParsedDocs
	}
	if parsed == nil {
		parsed = designdoc.Parse(mdFiles)
	}
	out.Files = nonNilSlice(parsed.Files)
	out.HasModularIndex = parsed.HasModularIndex
	if len(parsed.ServiceDocs) > 0 {
		out.ServiceDocs = maps.Clone(parsed.ServiceDocs)
	}
	if len(parsed.DecisionDocs) > 0 {
		out.DecisionDocs = maps.Clone(parsed.DecisionDocs)
	}
	out.MarkdownFiles = mdFiles
	for _, ref := range parsed.Refs {
		out.Refs = append(out.Refs, &genhighbay.StudioDesignDocRef{
			File:   ref.File,
			Line:   ref.Line,
			Kind:   string(ref.Kind),
			Target: ref.Target,
		})
	}
	return out
}

// nonNilSlice returns s when non-nil or an empty non-nil slice.
func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// derefStr returns *p or "" when p is nil.
func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// studioRepositoryHeadSnapshot reads and evaluates committed repository HEAD
// (when present) with the project folder's diagram layout.
// At first use the design runs only on a checkout a saved request's Start
// covers (headDesignRuns); before that the snapshot keeps the committed source
// and documents and reports awaiting_start.
func (c *ControlPlane) studioRepositoryHeadSnapshot(
	ctx context.Context,
	principal Principal,
	expectedHEAD *string,
) (*studioDesign, error) {
	c.initGate.RLock()
	defer c.initGate.RUnlock()

	if c.initPhase.Load() != nil {
		if expectedHEAD != nil {
			return nil, genhighbay.MakeConflict(errors.New("repository design is being initialized; reopen the design overview"))
		}
		return &studioDesign{snapshot: buildStudioSnapshotFromEval(
			"repository_head", nil, storyRefreshStateNone, false, nil,
			"{}", skepticStatusDidNotRun, nil, nil, nil, nil,
		)}, nil
	}

	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	repo, prefix, commit, err := currentProjectCommit(ctx, wsDir)
	if err != nil {
		return nil, err
	}
	if expectedHEAD != nil && commit != *expectedHEAD {
		return nil, genhighbay.MakeConflict(errors.New("repository HEAD changed; reopen the design overview"))
	}
	layout, layoutDigest, err := readProjectDiagramLayout(ctx, wsDir, wsDev, wsIno, repo, prefix, commit)
	if err != nil {
		return nil, err
	}
	layoutJSON, err := marshalMergedLayout(layout, nil)
	if err != nil {
		return nil, err
	}
	viewDigests, err := viewLayoutDigests(layout)
	if err != nil {
		return nil, err
	}

	if commit == "" {
		return &studioDesign{snapshot: buildStudioSnapshotFromEval(
			"repository_head", nil, storyRefreshStateNone, false, nil,
			layoutJSON, skepticStatusDidNotRun, nil, nil, nil, nil,
		)}, nil
	}

	headVerified, err := c.headCommitVerified(principal.ID, commit)
	if err != nil {
		return nil, err
	}
	var repositoryDocs *genhighbay.RepositoryDocumentCatalog
	if principal.Kind == CallerUser {
		repositoryDocs = c.studioRepositoryDocuments(ctx, repo, prefix, commit)
	}

	authored, entryDir, err := committedDesignAt(ctx, wsDir, repo, prefix, commit)
	if err != nil {
		res := buildStudioSnapshotFromEval(
			"repository_head", nil, storyRefreshStateFailed, false,
			[]*genhighbay.StudioDesignDiagnostic{committedStudioDiagnostic(err)},
			layoutJSON, skepticStatusDidNotRun, nil, nil, nil, nil,
		)
		res.HeadCommit = &commit
		res.LayoutDigest = &layoutDigest
		res.ViewLayoutDigests = viewDigests
		res.HeadVerified = headVerified
		res.RepositoryDocuments = repositoryDocs
		return &studioDesign{snapshot: res}, nil
	}

	hasGo := false
	for file := range authored {
		if strings.HasSuffix(file, ".go") {
			hasGo = true
			break
		}
	}
	var (
		sysEval      *designeval.SystemEvaluation
		refreshState = storyRefreshStateNone
		extraDiags   []*genhighbay.StudioDesignDiagnostic
		floorBlock   *genhighbay.DependencyFloorBlock
	)
	if hasGo {
		goModBytes, hasMod, err := readGitBlob(ctx, repo, commit, prefix+"go.mod")
		if err != nil {
			return nil, err
		}
		goSumBytes, hasSum, err := readGitBlob(ctx, repo, commit, prefix+"go.sum")
		if err != nil {
			return nil, err
		}
		runs := false
		if hasMod && hasSum {
			runs, err = c.headDesignRuns(ctx, commit)
			if err != nil {
				return nil, err
			}
			if !runs {
				// The source files and documents below stay readable.
				refreshState = designAwaitsStart
			}
		}
		if runs {
			manifests := map[string]string{"go.mod": string(goModBytes), "go.sum": string(goSumBytes)}
			evaluation, cancel := context.WithTimeout(ctx, defaultStoryRefreshTimeout)
			sysEval, err = c.evaluateSystemAt(evaluation, repo, prefix, commit, "", designeval.SystemSnapshot{
				Authored: authored, Manifests: manifests, EntryDir: entryDir,
			})
			timedOut := errors.Is(evaluation.Err(), context.DeadlineExceeded) && ctx.Err() == nil
			cancel()
			if err == nil && !timedOut {
				refreshState = sysEval.Outcome
			} else {
				var unavailable error
				floorBlock, extraDiags, unavailable = repositoryHeadEvaluationFailure(ctx, timedOut, err)
				if unavailable != nil {
					return nil, unavailable
				}
				sysEval = nil
				refreshState = storyRefreshStateFailed
			}
		}
	}
	if sysEval != nil && sysEval.ModelJSON == "" {
		if modelBytes, found, readErr := readGitBlob(ctx, repo, commit, prefix+"diagram/design.json"); readErr == nil && found {
			sysEval.ModelJSON = strings.TrimSpace(string(modelBytes))
		}
	}

	fallbackDocs := studioDesignDocsFromAuthored(authored, sysEval)
	res := buildStudioSnapshotFromEval(
		"repository_head", sysEval, refreshState, false, extraDiags,
		layoutJSON, skepticStatusDidNotRun, nil, nil, nil, fallbackDocs,
	)
	res.HeadCommit = &commit
	res.LayoutDigest = &layoutDigest
	res.ViewLayoutDigests = viewDigests
	res.HeadVerified = headVerified
	res.RepositoryDocuments = repositoryDocs
	res.DependencyFloorBlock = floorBlock
	// The committed design compared with itself has no affected services:
	// documentation requirements for untouched services stay out of this view.
	res.Diagnostics = studioPersonDiagnostics(res.Diagnostics, map[string]bool{}, unfinishedFlowKeysOf(sysEval))
	return &studioDesign{snapshot: res, evaluation: sysEval}, nil
}

// repositoryHeadEvaluationFailure is what the repository-head snapshot shows
// when evaluating the committed design failed with err or ran out of time.
// Go commands that may still run outrank the time limit: the person reads
// that Highbay kept their files, and the raw cause stays on the span. A time
// limit alone is unavailable. Otherwise the design failed: a dependency
// below Goa's floor is shown as its block, anything else as the failed phase.
func repositoryHeadEvaluationFailure(
	ctx context.Context, timedOut bool, err error,
) (*genhighbay.DependencyFloorBlock, []*genhighbay.StudioDesignDiagnostic, error) {
	span := trace.SpanFromContext(ctx)
	if stuck, unconfirmed := stopUnconfirmed(err, "design evaluation"); unconfirmed {
		span.RecordError(err)
		span.SetStatus(codes.Error, stuck)
		action, _, _ := designeval.EvaluationDiagnostic(err)
		return nil, []*genhighbay.StudioDesignDiagnostic{
			studioFailedDesignAction("System design evaluation failed", action, " "+stuck),
		}, nil
	}
	if timedOut {
		span.RecordError(context.DeadlineExceeded)
		span.SetStatus(codes.Error, "evaluate the committed design before the deadline")
		return nil, nil, genhighbay.MakeUnavailable(errors.New("The current design evaluation timed out."))
	}
	if floor := dependencyFloorBlock(designeval.ModuleFloorBlocks(err)); floor != nil {
		return floor, nil, nil
	}
	action, remedy, _ := designeval.EvaluationDiagnostic(err)
	return nil, []*genhighbay.StudioDesignDiagnostic{
		studioFailedDesignAction("System design evaluation failed", action, remedy),
	}, nil
}

// committedStudioDiagnostic reports whether Current design could read its
// committed files. A parser rejection carries the file and any known line.
func committedStudioDiagnostic(err error) *genhighbay.StudioDesignDiagnostic {
	diagnostic := studioFailedDesignAction("System design check failed", "reading the committed design", "")
	var source *committedDesignCanonicalError
	if !errors.As(err, &source) {
		if errors.Is(err, errCommittedDesignNotRegular) {
			diagnostic.Message = "A committed design file is a symbolic link or submodule. Replace it with a regular file and commit the change, then check the design again."
		}
		return diagnostic
	}
	diagnostic.File = &source.file
	var syntax scanner.ErrorList
	switch {
	case errors.As(err, &syntax) && len(syntax) > 0:
		diagnostic.Code = "compile_error"
		if line := syntax[0].Pos.Line; line > 0 {
			diagnostic.Line = &line
		}
		diagnostic.Message = "The committed Go design file has a syntax error. Correct the file and commit the change, then check the design again."
	case errors.Is(err, designversion.ErrInvalidGeneratedMarkdown):
		diagnostic.Message = "The committed design document has invalid generated Markdown markers. Correct the markers and commit the change, then check the design again."
	}
	return diagnostic
}

// studioChangeCardSnapshot builds the 4-layer StudioSnapshot for an owned
// Change Card's confirmed or proposed revision.
func (c *ControlPlane) studioChangeCardSnapshot(
	ctx context.Context,
	principal Principal,
	p *genhighbay.GetStudioSnapshotPayload,
	reviewID *genhighbay.ReviewID,
) (*studioDesign, error) {
	changeID := *p.ChangeID
	c.mu.RLock()
	record, err := c.ownedCardWorkflow(principal.ID, changeID)
	if err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	selected, err := studioReviewRevisionAt(&record, p.RequestRevision, reviewID)
	if err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	targetRev, subjectKind := selected.revision, selected.subjectKind
	isLatest, adopting, historical := selected.isLatest, selected.adopting, selected.historical
	var proposalArchitecture *genhighbay.ProposalArchitecture
	var architectureBlocker *genhighbay.StudioAgreementBlocker
	if subjectKind == "proposal" && !historical {
		architectureBlocker, err = c.architectureAgreementBlocker(ctx, record)
		if err != nil {
			c.mu.RUnlock()
			return nil, err
		}
		if principal.Kind == CallerUser {
			proposalArchitecture = targetRev.architectureReview.snapshot()
			if proposalArchitecture != nil {
				canOfferRepair := isLatest && (architectureBlocker == nil || record.drawingReviewForProposal() != nil)
				proposalArchitecture.SeparateRepair, err = c.separateArchitectureRepair(ctx, record, targetRev, canOfferRepair)
				if err != nil {
					c.mu.RUnlock()
					return nil, err
				}
			}
		}
	}

	if subjectKind == "confirmed" {
		targetRev.skepticFindings = record.agreementFindingsWithFollowup(targetRev)
	} else {
		targetRev.skepticFindings = record.skepticFindingsOnRevision(targetRev, targetRev.skepticFindings)
	}
	agreedPredecessors, earlierRequests, err := c.designPredecessors(record.owner, targetRev.card)
	if err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	workflow, err := record.revisionWorkflow(targetRev)
	if err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	reviewsPrograms := isLatest && subjectKind == "proposal"
	var programs agreementPrograms
	if reviewsPrograms {
		programs, err = c.bindAgreementPrograms(record.owner, targetRev, workflow)
		if err != nil {
			c.mu.RUnlock()
			return nil, err
		}
	}
	targetRev.evaluation.workflow = workflow
	assessment, err := c.assessWorkflowDecisions(record, targetRev, workflow)
	if err != nil {
		c.mu.RUnlock()
		return nil, err
	}

	// Capture the comparison baseline under c.mu before Drop can replace draft provenance.
	var baseline studioBaseline
	if selected.waiver != nil && selected.waiver.Evidence != nil {
		baseline, err = c.cards.waivedReviewBaseline(selected.waiver.Evidence)
	} else {
		baseline, err = c.studioComparisonBaseline(ctx, record, targetRev, adopting)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	programs, err = c.checkAgreementPrograms(ctx, programs, targetRev)
	if err != nil {
		return nil, err
	}
	if err := c.cards.readRevisionDetail(&targetRev); err != nil {
		return nil, err
	}
	if !hasStudioActionEvidence(targetRev.systemEval) {
		return nil, genhighbay.MakeConflict(errors.New(
			"This saved design lacks the action evidence required by this version of Highbay. " +
				"Open it with the Highbay version that saved it, or start a new request.",
		))
	}
	changeBaseline := baseline.forDesignChanges()
	if err := c.cards.readBoundEvaluation(&changeBaseline.evaluation, &changeBaseline.binding); err != nil {
		return nil, err
	}
	var baselineAuthored map[string]string
	if changeBaseline.designCommit != "" {
		baselineAuthored, err = c.cards.readAuthoredDesign(ctx, changeBaseline.designCommit)
		if err != nil {
			return nil, err
		}
	}

	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	readCommittedLayout := !historical && c.initPhase.Load() == nil
	changeLayout := func(ctx context.Context) (string, error) {
		if targetRev.agreedLayoutJSON != "" {
			return targetRev.agreedLayoutJSON, nil
		}
		var committedLayout map[string]json.RawMessage
		if readCommittedLayout {
			repo, prefix, commit, err := currentProjectCommit(ctx, wsDir)
			if err != nil {
				return "", err
			}
			committedLayout, _, err = readProjectDiagramLayout(ctx, wsDir, wsDev, wsIno, repo, prefix, commit)
			if err != nil {
				return "", err
			}
		}
		return marshalMergedLayout(committedLayout, record.diagramLayouts)
	}

	var opState string
	var opDiag *genhighbay.StudioDesignDiagnostic
	if isLatest && subjectKind == "proposal" {
		opState, opDiag = c.activeProposalOpState(principal.ID, changeID, wsDir, wsDev, wsIno)
	}
	refreshState, _ := effectiveWorkflowRefreshState(workflow, targetRev.designCommit != "", opState, opDiag)
	stale := opState == storyRefreshStateFailed && (workflow != nil || targetRev.designCommit != "")
	var extraDiags []*genhighbay.StudioDesignDiagnostic
	if opDiag != nil {
		extraDiags = append(extraDiags, opDiag)
	}

	authoredFiles, err := c.cards.readAuthoredDesign(ctx, targetRev.designCommit)
	if err != nil {
		return nil, err
	}
	fallbackDocs := studioDesignDocsFromAuthored(authoredFiles, targetRev.systemEval)

	skepticStatus := targetRev.skepticStatus
	if skepticStatus == "" {
		if targetRev.reviewableForSkeptic() && subjectKind == "proposal" {
			skepticStatus = skepticStatusPending
		} else {
			skepticStatus = skepticStatusDidNotRun
		}
	}

	assessment.applied = record.studioAppliedAnswers(targetRev)
	decisionAnswers := targetRev.decisionAnswers
	if subjectKind == "proposal" && isLatest {
		decisionAnswers, err = record.proposedDecisionAnswers(targetRev)
		if err != nil {
			return nil, err
		}
	}
	res := buildStudioSnapshotFromEval(
		subjectKind,
		targetRev.systemEval,
		refreshState,
		stale,
		extraDiags,
		"",
		skepticStatus,
		targetRev.skepticFindings,
		decisionAnswers,
		&assessment,
		fallbackDocs,
	)
	var attemptedReview *genhighbay.ReviewID
	if subjectKind == "proposal" && isLatest && !historical {
		attemptedReview = targetRev.attemptedReviewID()
		if targetRev.skepticPass.ReviewID != "" && targetRev.owesSkepticReview() {
			res.DefectsToRecheck = nonNilSlice(openDefectIDs(res.SkepticFindings))
		}
	}
	if reviewsPrograms {
		res.NewServiceCode = slices.DeleteFunc(res.NewServiceCode, func(placement *genhighbay.ServicePlacement) bool {
			return placement.AdoptedCommandFileCount != nil && !programs.shows(placement.ServiceKey)
		})
	}
	// Every card view (proposal, confirmed, or historical) shows the same
	// person-visible list, scoped by this revision's stored baseline:
	// documentation for affected services only and unfinished-Flow draft
	// notes removed. Agreement readiness consumes the identical list below.
	serviceChanges, err := c.agreementServiceChanges(ctx, &baseline, targetRev, workflow)
	if err != nil {
		return nil, err
	}
	res.Diagnostics = agreementDesignDiagnostics(baseline, workflow, serviceChanges, res.Diagnostics)
	if refreshState == designeval.OutcomeSucceededWithDiagnostics && len(res.Diagnostics) == 0 &&
		workflow != nil && !slices.ContainsFunc(workflow.Diagnostics, isDraftRefreshDiagnostic) {
		res.RefreshState = storyRefreshStateSucceeded
	}
	var dependencyBlocker *genhighbay.StudioAgreementBlocker
	if isLatest && !historical && targetRev.reviewsDependencies() {
		dependencyBlocker = c.studioProposalDependencies(ctx, res, record, targetRev, wsDir, principal.Kind == CallerUser)
	}
	if subjectKind == "proposal" && !historical {
		res.ProposalArchitecture = proposalArchitecture
		res.Agreement = computeAgreementFromWorkflow(
			targetRev,
			workflow,
			assessment,
			baseline,
			serviceChanges,
			res.RefreshState,
			res.Diagnostics,
			cmp.Or(architectureBlocker, record.designUpdateAgreementBlocker(), record.agreedObligationBlocker(), programs.blocker()),
			dependencyBlocker,
		)
		res.Agreement.Review = newAgreementReview(record, targetRev, workflow, assessment)
	}
	populateStudioSnapshotChanges(res, targetRev, changeBaseline.comparedWith, changeBaseline.projectCommit,
		changeBaseline.evaluation, baselineAuthored)
	if targetRev.designCommit != "" && (res.ComparedWith != "none" || changeBaseline.comparedWith == "none") {
		res.EmbeddedDesignChanges, err = c.cards.embeddedChanges(
			ctx, changeBaseline.designCommit, targetRev.designCommit, baselineAuthored, authoredFiles,
		)
		if err != nil {
			return nil, err
		}
	}
	cid := targetRev.card.ChangeID
	rev := targetRev.card.RequestRevision
	res.ChangeID = &cid
	res.RequestRevision = &rev
	if principal.Kind == CallerUser && targetRev.baselineCommit != "" {
		res.RepositoryDocumentCommit = new(genhighbay.RepositoryCommit(targetRev.baselineCommit))
	}
	res.BasedOn = earlierRequests
	res.AgreedPredecessors = agreedPredecessors
	design := &studioDesign{
		snapshot: res, evaluation: targetRev.systemEval, architecture: targetRev.architecture,
		attemptedReview: attemptedReview, changeLayout: changeLayout,
	}
	if reviewID != nil {
		design.reviewID = string(*reviewID)
	}
	return design, nil
}

// hasStudioActionEvidence checks the selected revision before opening it in
// Studio. An unevaluated proposal or a step with an empty action list is valid.
func hasStudioActionEvidence(eval *designeval.SystemEvaluation) bool {
	if eval == nil {
		return true
	}
	for _, flow := range eval.Flows {
		for _, step := range flow.Steps {
			if step.UsesTools == nil {
				return false
			}
		}
	}
	missingWork := func(tool *genhighbay.ToolContract) bool {
		return tool.Work.Kind() == ""
	}
	if slices.ContainsFunc(eval.Tools, missingWork) {
		return false
	}
	for _, service := range eval.ServiceContracts {
		if slices.ContainsFunc(service.AgentTools, missingWork) {
			return false
		}
	}
	return true
}

// headCommitVerified reports whether owner has a completed passing verification
// run whose candidate commit equals headCommit, or a confirmed card whose
// recorded approval matches headCommit. A readable passing run is real
// evidence for its exact head even when another change has a damaged run,
// and even when its own change has an older damaged run: only a damaged run
// newer than the newest readable one holds a change out of the latest map
// (see verifyrun.LatestByChange), because then newest cannot be trusted.
// A recorded approval below still counts on its own.
func (c *ControlPlane) headCommitVerified(owner, headCommit string) (bool, error) {
	if headCommit == "" {
		return false, nil
	}
	if c.runsDir != "" {
		// Damaged runs never verify a head (see the function comment).
		latest, _, err := verifyrun.LatestByChange(c.runsDir, owner)
		if err != nil {
			return false, err
		}
		if designCommitVerified(owner, headCommit, latest, nil) {
			return true, nil
		}
	}
	c.mu.RLock()
	records, err := c.cards.all()
	c.mu.RUnlock()
	if err != nil {
		return false, err
	}
	return designCommitVerified(owner, headCommit, nil, records), nil
}

// designCommitVerified uses the same passing run or saved approval evidence
// in Current design and in the workspace overview that opens it.
func designCommitVerified(owner, commit string, latest map[string]verifyrun.Run, records []storedChangeCard) bool {
	for _, run := range latest {
		if run.Request.Plan.CandidateCommit == commit && run.Passed() {
			return true
		}
	}
	for _, rec := range records {
		if rec.owner == owner && rec.card.Approval != nil && rec.card.Approval.CandidateCommit == commit {
			return true
		}
	}
	return false
}

// storyOpStateAt returns the state and diagnostic of owner's Story refresh
// operation for the workspace identified by (wsDir, wsDev, wsIno), acquiring
// only storyRefreshMu so callers holding c.mu never invert workspaceMu -> c.mu.
func (c *ControlPlane) storyOpStateAt(key storyRefreshKey) (string, *genhighbay.StudioDesignDiagnostic) {
	if key.workspaceDir == "" {
		return "", nil
	}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	op := c.storyRefreshes[key]
	if op == nil {
		return "", nil
	}
	return op.state, op.diagnostic
}

// studioReviewRevisionAt binds a Skeptic read to the assigned pass when the
// same revision can have different baselines, choices, or waivers over time.
func studioReviewRevisionAt(
	record *storedChangeCard, requestRevision *string, reviewID *genhighbay.ReviewID,
) (studioRevisionSelection, error) {
	if reviewID == nil {
		return studioRevisionAt(record, requestRevision)
	}
	id := string(*reviewID)
	wanted := derefStr(requestRevision)
	waived, active := record.waivedSkepticReview(id)
	if waived.ReviewID != "" && waived.ProposalRevision == wanted {
		// The core request is content-addressed. Only the waived occurrence's
		// evaluation and effective choices can supply the inspection inputs.
		revision, found, err := record.revisionMetadataAt(wanted)
		if err != nil {
			return studioRevisionSelection{}, err
		}
		if !found && active {
			revision = record.revisionInForce()
			card := *revision.card
			card.RequestRevision = wanted
			revision.card = &card
		} else if !found {
			return studioRevisionSelection{}, genhighbay.MakeConflict(errors.New("the saved proposal for this waived review is unavailable"))
		}
		if witness := waived.Evidence; witness != nil {
			revision.designCommit = witness.DesignCommit
			revision.systemEval = nil
			revision.evaluation = evaluationBinding{ref: &witness.Evaluation}
			revision.decisionAnswers = witness.DecisionAnswers
		}
		return studioRevisionSelection{
			revision: revision, subjectKind: "proposal", historical: true, waiver: &waived,
		}, nil
	}
	latest := record.latest()
	if latest.skepticPass.ReviewID == id && latest.card.Status == StatusNeedsConfirmation {
		past := record.designHistory[wanted].Revision
		if wanted == latest.card.RequestRevision || (past != nil && past.SkepticPass.ReviewID == id) {
			return studioRevisionAt(record, requestRevision)
		}
	}
	return studioRevisionSelection{}, genhighbay.MakeConflict(errors.New("this proposal no longer belongs to the assigned review. Read get_skeptic_assignment again."))
}

// studioRevisionAt resolves the exact saved revision or the latest design.
// For an archived revision it selects that revision's diagram layouts on the
// locally loaded card, so readers see the same design and layout.
func studioRevisionAt(record *storedChangeCard, requestRevision *string) (studioRevisionSelection, error) {
	changeID := record.card.ChangeID
	var (
		targetRev   storedRevision
		subjectKind string
		isLatest    bool
		adopting    bool
		historical  bool
	)
	baseRev := record.revisionInForce()

	if requestRevision != nil {
		want := *requestRevision
		archived, hasArchive := record.designHistory[want]
		switch {
		case record.proposed != nil && record.proposed.card.RequestRevision == want:
			targetRev = *record.proposed
			subjectKind = "proposal"
			isLatest = true
			adopting = true
		case record.card.RequestRevision == want:
			targetRev = baseRev
			if record.card.Status == StatusConfirmed {
				subjectKind = "confirmed"
			} else {
				subjectKind = "proposal"
			}
			isLatest = record.proposed == nil
		case want != "" && record.earlyAgreementReview.ProposalRevision == want:
			// Agreement preserves the evaluated design under a new digest.
			// The Skeptic still reports on the proposal it was asked to read.
			targetRev = baseRev
			card := *baseRev.card
			card.RequestRevision = want
			targetRev.card = &card
			subjectKind = "confirmed"
		case hasArchive:
			selected, _, err := record.revisionMetadataAt(want)
			if err != nil {
				return studioRevisionSelection{}, err
			}
			targetRev = selected
			record.diagramLayouts = archived.Layouts
			historical = true
			subjectKind = "proposal"
			if targetRev.card.Status == StatusConfirmed {
				subjectKind = "confirmed"
			}
		default:
			return studioRevisionSelection{}, genhighbay.MakeConflict(fmt.Errorf(
				"request_revision %q does not name a saved design for %q",
				want, changeID,
			))
		}
	} else if record.proposed != nil {
		targetRev = *record.proposed
		subjectKind = "proposal"
		isLatest = true
		adopting = true
	} else {
		targetRev = baseRev
		isLatest = true
		if record.card.Status == StatusConfirmed {
			subjectKind = "confirmed"
		} else {
			subjectKind = "proposal"
		}
	}

	return studioRevisionSelection{
		revision: targetRev, subjectKind: subjectKind, isLatest: isLatest,
		adopting: adopting, historical: historical,
	}, nil
}
