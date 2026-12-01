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
	"maps"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// GetStudioSnapshot returns the 4-layer System Studio snapshot for repository
// HEAD (when p.ChangeID is nil) or for an owned Change Card revision.
func (c *ControlPlane) GetStudioSnapshot(
	ctx context.Context,
	p *genhighbay.GetStudioSnapshotPayload,
) (*genhighbay.StudioSnapshotResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_studio_snapshot")
	defer span.End()

	if p == nil || p.ChangeID == nil {
		span.SetAttributes(attribute.String("highbay.studio.subject_kind", "repository_head"))
		return c.studioRepositoryHeadSnapshot(ctx, principal)
	}
	span.SetAttributes(attribute.String("highbay.change_id", *p.ChangeID))
	return c.studioChangeCardSnapshot(ctx, principal, p)
}

// buildStudioSnapshotFromEval constructs a complete StudioSnapshotResult with
// non-nil required slices and maps from an optional SystemEvaluation.
func buildStudioSnapshotFromEval(
	subjectKind string,
	sysEval *designeval.SystemEvaluation,
	refreshState string,
	stale bool,
	extraDiags []*genhighbay.StudioDesignDiagnosticItem,
	layoutJSON string,
	baselineDirty bool,
	skepticStatus string,
	skepticFindings []*genhighbay.SkepticFindingItem,
	decisionAnswers []*genhighbay.DecisionAnswerStateItem,
	fallbackDocs *genhighbay.StudioDesignDocsItem,
) *genhighbay.StudioSnapshotResult {
	res := &genhighbay.StudioSnapshotResult{
		SubjectKind:         subjectKind,
		HeadVerified:        false,
		RefreshState:        refreshState,
		Stale:               stale,
		Diagnostics:         []*genhighbay.StudioDesignDiagnosticItem{},
		ModelJSON:           "",
		LayoutJSON:          cmp.Or(layoutJSON, "{}"),
		BaselineLayoutDirty: baselineDirty,
		Areas:               []*genhighbay.StudioAreaItem{},
		Flows:               []*genhighbay.StudioFlowItem{},
		Decisions:           []*genhighbay.StudioDecisionItem{},
		DecisionAnswers:     nonNilSlice(cloneDecisionAnswers(decisionAnswers)),
		SkepticStatus:       cmp.Or(skepticStatus, skepticStatusDidNotRun),
		SkepticFindings:     nonNilSlice(cloneSkepticFindings(skepticFindings)),
		TraceTicks:          []*genhighbay.TraceTickItem{},
		ServiceContracts:    []*genhighbay.StudioServiceContractItem{},
		PulseStreams:        []*genhighbay.StudioPulseStreamItem{},
		PulsePools:          []*genhighbay.StudioPulsePoolItem{},
		DesignDocs:          emptyStudioDesignDocs(),
		ComparedWith:        "none",
		Changes:             []*genhighbay.StudioChangeItem{},
	}
	if fallbackDocs != nil {
		res.DesignDocs = fallbackDocs
	}
	if len(extraDiags) > 0 {
		res.Diagnostics = append(res.Diagnostics, extraDiags...)
	}
	if sysEval != nil {
		res.ModelJSON = sysEval.ModelJSON
		res.Areas = nonNilSlice(sysEval.Areas)
		res.Flows = nonNilSlice(sysEval.Flows)
		res.Decisions = nonNilSlice(sysEval.Decisions)
		res.TraceTicks = nonNilSlice(sysEval.TraceTicks)
		res.ServiceContracts = nonNilSlice(sysEval.ServiceContracts)
		res.PulseStreams = nonNilSlice(sysEval.PulseStreams)
		res.PulsePools = nonNilSlice(sysEval.PulsePools)
		if sysEval.StudioDocs != nil {
			res.DesignDocs = normalizeStudioDesignDocs(sysEval.StudioDocs)
		}
		res.Diagnostics = append(res.Diagnostics, sysEval.Diagnostics...)
	}
	linkSkepticFindingsToDecisions(res.SkepticFindings, res.Decisions)
	return res
}

// emptyStudioDesignDocs returns an initialized empty StudioDesignDocsItem.
func emptyStudioDesignDocs() *genhighbay.StudioDesignDocsItem {
	return &genhighbay.StudioDesignDocsItem{
		Files:           []string{},
		HasModularIndex: false,
		ServiceDocs:     map[string]string{},
		DecisionDocs:    map[string]string{},
		Refs:            []*genhighbay.StudioDesignDocRefItem{},
		MarkdownFiles:   map[string]string{},
		SourceFiles:     map[string]string{},
	}
}

// normalizeStudioDesignDocs guarantees non-nil slices and maps on docs.
func normalizeStudioDesignDocs(docs *genhighbay.StudioDesignDocsItem) *genhighbay.StudioDesignDocsItem {
	out := emptyStudioDesignDocs()
	if docs == nil {
		return out
	}
	out.HasModularIndex = docs.HasModularIndex
	if len(docs.Files) > 0 {
		out.Files = slices.Clone(docs.Files)
	}
	if len(docs.ServiceDocs) > 0 {
		out.ServiceDocs = maps.Clone(docs.ServiceDocs)
	}
	if len(docs.DecisionDocs) > 0 {
		out.DecisionDocs = maps.Clone(docs.DecisionDocs)
	}
	if len(docs.Refs) > 0 {
		out.Refs = slices.Clone(docs.Refs)
	}
	if len(docs.MarkdownFiles) > 0 {
		out.MarkdownFiles = maps.Clone(docs.MarkdownFiles)
	}
	if len(docs.SourceFiles) > 0 {
		out.SourceFiles = maps.Clone(docs.SourceFiles)
	}
	return out
}

// studioDesignDocsFromAuthored builds a StudioDesignDocsItem directly from
// authored design and Markdown files when full Go evaluation has not run.
func studioDesignDocsFromAuthored(authored map[string]string) *genhighbay.StudioDesignDocsItem {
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
	parsed := designdoc.Parse(mdFiles)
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
		out.Refs = append(out.Refs, &genhighbay.StudioDesignDocRefItem{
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
// (when present) and overlays any unwritten baseline_layout.json entries.
func (c *ControlPlane) studioRepositoryHeadSnapshot(
	ctx context.Context,
	principal Principal,
) (*genhighbay.StudioSnapshotResult, error) {
	c.initGate.RLock()
	defer c.initGate.RUnlock()

	baselineMap, err := c.loadBaselineLayoutMap()
	if err != nil {
		return nil, err
	}
	baselineDirty := len(baselineMap) > 0

	if c.initPhase.Load() != nil {
		layoutStr, err := marshalMergedLayout(nil, baselineMap)
		if err != nil {
			return nil, err
		}
		return buildStudioSnapshotFromEval(
			"repository_head", nil, storyRefreshStateNone, false, nil,
			layoutStr, baselineDirty, skepticStatusDidNotRun, nil, nil, nil,
		), nil
	}

	wsDir, _, _ := c.currentWorkspaceTarget()
	repo, prefix, commit, err := currentProjectCommit(ctx, wsDir)
	if err != nil {
		return nil, err
	}
	committedLayout, err := c.readCommittedOrWorkspaceDiagramLayout(ctx, wsDir, repo, prefix, commit)
	if err != nil {
		return nil, err
	}
	layoutJSON, err := marshalMergedLayout(committedLayout, baselineMap)
	if err != nil {
		return nil, err
	}

	if commit == "" {
		return buildStudioSnapshotFromEval(
			"repository_head", nil, storyRefreshStateNone, false, nil,
			layoutJSON, baselineDirty, skepticStatusDidNotRun, nil, nil, nil,
		), nil
	}

	headVerified, err := c.headCommitVerified(principal.ID, commit)
	if err != nil {
		return nil, err
	}

	authored, err := committedDesignAt(ctx, wsDir, repo, prefix, commit)
	if err != nil {
		diagMsg := err.Error()
		res := buildStudioSnapshotFromEval(
			"repository_head", nil, storyRefreshStateFailed, false,
			[]*genhighbay.StudioDesignDiagnosticItem{{Code: "compile_error", Message: diagMsg}},
			layoutJSON, baselineDirty, skepticStatusDidNotRun, nil, nil, nil,
		)
		res.HeadCommit = &commit
		res.HeadVerified = headVerified
		return res, nil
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
		extraDiags   []*genhighbay.StudioDesignDiagnosticItem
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
		if hasMod && hasSum {
			manifests := map[string]string{
				"go.mod": string(goModBytes),
				"go.sum": string(goSumBytes),
			}
			evalRes, evalErr := c.evaluator.EvaluateSystem(ctx, authored, manifests)
			if evalErr != nil {
				msg := designeval.GenerationDiagnostic(evalErr)
				refreshState = storyRefreshStateFailed
				extraDiags = []*genhighbay.StudioDesignDiagnosticItem{{
					Code:    "compile_error",
					Message: msg,
				}}
			} else {
				sysEval = evalRes
				refreshState = evalRes.Outcome
			}
		}
	}
	if sysEval != nil && sysEval.ModelJSON == "" {
		if modelBytes, found, readErr := readGitBlob(ctx, repo, commit, prefix+"diagram/design.json"); readErr == nil && found {
			sysEval.ModelJSON = strings.TrimSpace(string(modelBytes))
		}
	}

	fallbackDocs := studioDesignDocsFromAuthored(authored)
	res := buildStudioSnapshotFromEval(
		"repository_head", sysEval, refreshState, false, extraDiags,
		layoutJSON, baselineDirty, skepticStatusDidNotRun, nil, nil, fallbackDocs,
	)
	res.HeadCommit = &commit
	res.HeadVerified = headVerified
	return res, nil
}

// studioChangeCardSnapshot builds the 4-layer StudioSnapshotResult for an owned
// Change Card's confirmed or proposed revision.
func (c *ControlPlane) studioChangeCardSnapshot(
	ctx context.Context,
	principal Principal,
	p *genhighbay.GetStudioSnapshotPayload,
) (*genhighbay.StudioSnapshotResult, error) {
	changeID := *p.ChangeID
	c.mu.RLock()
	record, exists, err := c.cards.load(changeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", changeID))
	}
	if record.owner != principal.ID {
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, changeID))
	}

	var (
		targetRev   storedRevision
		subjectKind string
		isLatest    bool
	)
	baseRev := storedRevision{
		card:                record.card,
		designSource:        record.designSource,
		designDeps:          record.designDeps,
		stories:             record.stories,
		architecture:        record.architecture,
		systemEval:          record.systemEval,
		goMod:               record.goMod,
		madeFrom:            record.madeFrom,
		skepticStatus:       record.skepticStatus,
		skepticFindings:     record.skepticFindings,
		decisionAnswers:     record.decisionAnswers,
		verifiedTransitions: record.verifiedTransitions,
	}

	if p.RequestRevision != nil {
		want := *p.RequestRevision
		switch {
		case record.proposed != nil && record.proposed.card.RequestRevision == want:
			targetRev = *record.proposed
			subjectKind = "proposal"
			isLatest = true
		case record.card.RequestRevision == want:
			targetRev = baseRev
			if record.card.Status == StatusConfirmed {
				subjectKind = "confirmed"
			} else {
				subjectKind = "proposal"
			}
			isLatest = record.proposed == nil
		default:
			return nil, genhighbay.MakeConflict(fmt.Errorf(
				"request_revision %q names neither the revision in force nor the waiting proposed revision of %q",
				want, changeID,
			))
		}
	} else {
		targetRev = record.latest()
		isLatest = true
		if record.proposed == nil && record.card.Status == StatusConfirmed {
			subjectKind = "confirmed"
		} else {
			subjectKind = "proposal"
		}
	}

	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	var (
		repo            string
		prefix          string
		committedLayout map[string]json.RawMessage
	)
	if c.initPhase.Load() == nil {
		var commit string
		var commitErr error
		repo, prefix, commit, commitErr = currentProjectCommit(ctx, wsDir)
		if commitErr != nil {
			return nil, commitErr
		}
		var layoutErr error
		committedLayout, layoutErr = c.readCommittedOrWorkspaceDiagramLayout(ctx, wsDir, repo, prefix, commit)
		if layoutErr != nil {
			return nil, layoutErr
		}
	}
	layoutJSON, err := marshalMergedLayout(committedLayout, record.diagramLayouts)
	if err != nil {
		return nil, err
	}

	var opState, opDiag string
	if isLatest && subjectKind == "proposal" {
		opState, opDiag = c.activeProposalOpState(principal.ID, changeID, wsDir, wsDev, wsIno)
	}
	refreshState, _ := effectiveProposalRefreshState(
		targetRev.systemEval,
		targetRev.designSource != "",
		opState,
		opDiag,
	)
	stale := opState == storyRefreshStateFailed && (targetRev.systemEval != nil || targetRev.designSource != "")
	var extraDiags []*genhighbay.StudioDesignDiagnosticItem
	if opState == storyRefreshStateFailed && opDiag != "" {
		extraDiags = append(extraDiags, &genhighbay.StudioDesignDiagnosticItem{
			Code:    "compile_error",
			Message: opDiag,
		})
	}

	authoredFiles, err := decodeDesignSource(targetRev.designSource)
	if err != nil {
		return nil, err
	}
	fallbackDocs := studioDesignDocsFromAuthored(authoredFiles)

	skepticStatus := targetRev.skepticStatus
	if skepticStatus == "" {
		if targetRev.systemEval != nil && subjectKind == "proposal" {
			skepticStatus = skepticStatusPending
		} else {
			skepticStatus = skepticStatusDidNotRun
		}
	}

	res := buildStudioSnapshotFromEval(
		subjectKind,
		targetRev.systemEval,
		refreshState,
		stale,
		extraDiags,
		layoutJSON,
		false,
		skepticStatus,
		targetRev.skepticFindings,
		targetRev.decisionAnswers,
		fallbackDocs,
	)
	if subjectKind == "proposal" {
		var baselineEval *designeval.SystemEvaluation
		var baselineAuthored map[string]string
		if record.proposed != nil && targetRev.card.RequestRevision == record.proposed.card.RequestRevision && record.systemEval != nil {
			decoded, decErr := decodeDesignSource(record.designSource)
			if decErr != nil {
				return nil, decErr
			}
			baselineEval = record.systemEval
			baselineAuthored = decoded
		} else if record.proposed == nil && record.card.Status != StatusConfirmed && record.baselineEval != nil {
			decoded, decErr := decodeDesignSource(record.baselineDesignSource)
			if decErr != nil {
				return nil, decErr
			}
			baselineEval = record.baselineEval
			baselineAuthored = decoded
		}
		res.Agreement = computeStudioAgreementReadiness(
			targetRev,
			baselineEval,
			baselineAuthored,
			refreshState,
			res.Diagnostics,
			skepticStatus,
		)
	}
	if err := populateStudioSnapshotChanges(res, record, targetRev); err != nil {
		return nil, err
	}
	cid := targetRev.card.ChangeID
	rev := targetRev.card.RequestRevision
	res.ChangeID = &cid
	res.RequestRevision = &rev
	return res, nil
}

// populateStudioSnapshotChanges fills ComparedWith, BaseCommit, and Changes on
// res from stored evaluations and design sources without invoking the compiler.
func populateStudioSnapshotChanges(
	res *genhighbay.StudioSnapshotResult,
	record storedChangeCard,
	targetRev storedRevision,
) error {
	if targetRev.systemEval == nil {
		return nil
	}
	if record.proposed != nil &&
		targetRev.card.RequestRevision == record.proposed.card.RequestRevision &&
		record.card.Status == StatusConfirmed &&
		record.systemEval != nil {
		baseDocs, err := studioDocsForEvalOrSource(record.systemEval, record.designSource)
		if err != nil {
			return err
		}
		res.ComparedWith = "confirmed_revision"
		res.Changes = computeStudioChanges(record.systemEval, targetRev.systemEval, baseDocs, res.DesignDocs)
		return nil
	}
	if record.baselineEval != nil {
		baseDocs, err := studioDocsForEvalOrSource(record.baselineEval, record.baselineDesignSource)
		if err != nil {
			return err
		}
		res.ComparedWith = "base_commit"
		baseCommit := ""
		if targetRev.madeFrom != nil && targetRev.madeFrom.Start.ProjectCommit != "" {
			baseCommit = targetRev.madeFrom.Start.ProjectCommit
		} else if record.madeFrom != nil && record.madeFrom.Start.ProjectCommit != "" {
			baseCommit = record.madeFrom.Start.ProjectCommit
		}
		if baseCommit != "" {
			res.BaseCommit = &baseCommit
		}
		res.Changes = computeStudioChanges(record.baselineEval, targetRev.systemEval, baseDocs, res.DesignDocs)
	}
	return nil
}

// studioDocsForEvalOrSource returns normalized StudioDocs from sysEval when
// available, or parses Markdown files directly from designSource otherwise.
func studioDocsForEvalOrSource(
	sysEval *designeval.SystemEvaluation,
	designSource string,
) (*genhighbay.StudioDesignDocsItem, error) {
	if sysEval != nil && sysEval.StudioDocs != nil {
		return normalizeStudioDesignDocs(sysEval.StudioDocs), nil
	}
	decoded, err := decodeDesignSource(designSource)
	if err != nil {
		return nil, err
	}
	return studioDesignDocsFromAuthored(decoded), nil
}

// headCommitVerified reports whether owner has a completed passing verification
// run whose candidate commit equals headCommit, or a confirmed card whose
// recorded approval matches headCommit.
func (c *ControlPlane) headCommitVerified(owner, headCommit string) (bool, error) {
	if headCommit == "" {
		return false, nil
	}
	if c.runsDir != "" {
		latest, err := verifyrun.LatestByChange(c.runsDir, owner)
		if err != nil {
			return false, err
		}
		for _, run := range latest {
			if run.State.Kind == verifyrun.StateCompleted &&
				run.State.Report.Passed &&
				run.Request.Plan.CandidateCommit == headCommit {
				return true, nil
			}
		}
	}
	c.mu.RLock()
	records, err := c.cards.all()
	c.mu.RUnlock()
	if err != nil {
		return false, err
	}
	for _, rec := range records {
		if rec.owner == owner && rec.card.Approval != nil && rec.card.Approval.CandidateCommit == headCommit {
			return true, nil
		}
	}
	return false, nil
}

// currentWorkspaceStoryOpState returns the state and diagnostic of owner's
// current Story refresh operation for the bound workspace without mutating it.
func (c *ControlPlane) currentWorkspaceStoryOpState(owner string) (state, diagnostic string) {
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	return c.storyOpStateAt(owner, wsDir, wsDev, wsIno)
}

// storyOpStateAt returns the state and diagnostic of owner's Story refresh
// operation for the workspace identified by (wsDir, wsDev, wsIno), acquiring
// only storyRefreshMu so callers holding c.mu never invert workspaceMu -> c.mu.
func (c *ControlPlane) storyOpStateAt(owner, wsDir string, wsDev, wsIno uint64) (state, diagnostic string) {
	if wsDir == "" {
		return "", ""
	}
	key := storyRefreshKey{
		owner:        owner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	op := c.storyRefreshes[key]
	if op == nil {
		return "", ""
	}
	return op.state, op.diagnostic
}
