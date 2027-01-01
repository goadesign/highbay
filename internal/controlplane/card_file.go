// This file validates a saved Change Card and projects it for workflow readers.
package controlplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// decodeCardBytes decodes and validates a saved cardFile payload. When
// requireExactID is true, f.Card.ChangeID must equal label; otherwise label is
// the card filename and f.Card.ChangeID must hash to fileName.
func decodeCardBytes(label, fileName string, requireExactID bool, data []byte) (storedChangeCard, error) {
	f, err := decodeCardFile(label, data)
	if err != nil {
		return storedChangeCard{}, err
	}
	return cardFromFile(label, fileName, requireExactID, f)
}

// decodeCardFile reads the on-disk shape before projecting a workflow record.
func decodeCardFile(label string, data []byte) (cardFile, error) {
	return decodeCardReader(label, bytes.NewReader(data))
}

// decodeCardReader also serves conversion, which streams from the previous-format file.
func decodeCardReader(label string, input io.Reader) (cardFile, error) {
	var f cardFile
	dec := json.NewDecoder(input)
	if err := dec.Decode(&f); err != nil {
		return cardFile{}, fmt.Errorf("decode change card %q: %w", label, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return cardFile{}, fmt.Errorf("decode change card %q: trailing data", label)
	}
	return f, nil
}

// cardFromFile validates and projects one workflow record without changing
// the file's original saved values.
func cardFromFile(label, fileName string, requireExactID bool, f cardFile) (storedChangeCard, error) {
	if f.Card == nil || f.Card.ChangeID == "" || f.Owner == "" {
		return storedChangeCard{}, fmt.Errorf("change card file for %q does not hold that card", label)
	}
	if requireExactID && f.Card.ChangeID != label {
		return storedChangeCard{}, fmt.Errorf("change card file for %q does not hold that card", label)
	}
	sum := sha256.Sum256([]byte(f.Card.ChangeID))
	if hex.EncodeToString(sum[:])+".json" != fileName {
		return storedChangeCard{}, fmt.Errorf("change card file for %q does not hold that card", label)
	}
	if err := validateEvaluationFields(f.SystemEval, f.Evaluation, f.BaselineEval, f.BaselineEvaluation); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q: %w", label, err)
	}
	currentEvaluation := evaluationBinding{ref: f.Evaluation}
	// A recorded review pass was admitted against the proposal's scope.
	// Older records without a pass use the saved evaluation's eligibility.
	if (f.SystemEval != nil || f.Evaluation != nil) &&
		f.SkepticPass.DraftSeq == 0 && !currentEvaluation.reviewable(f.SystemEval) {
		if f.SkepticStatus == skepticStatusPending || f.SkepticStatus == skepticStatusRunning {
			f.SkepticStatus = skepticStatusDidNotRun
		}
		f.RevisionTargets = maps.Clone(f.RevisionTargets)
		delete(f.RevisionTargets, f.Card.RequestRevision)
		if len(f.RevisionTargets) == 0 {
			f.RevisionTargets = nil
		}
	}
	if err := validateRevisionMetadata(f.Architecture, f.ArchitectureDigest, f.DesignCommit, f.MadeFrom, f.Evaluation); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q metadata: %w", label, err)
	}
	if err := f.ArchitectureReview.validate(f.BaselineCommit, f.Card.Status); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q architecture review: %w", label, err)
	}
	if err := validateArchitectureRepairs(f.ArchitectureRepairs); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q drawing reviews: %w", label, err)
	}
	card, stories, err := decodeRevision(
		label, f.Owner, f.Card, f.DesignCommit, f.DependencyReview, f.DesignDeps, f.Stories,
		f.SkepticStatus, f.SkepticFindings, f.DecisionAnswers, f.DecisionChanges,
		f.ArchitectureReview.revisionIdentity(f.BaselineCommit),
		f.MadeFrom,
	)
	if err != nil {
		return storedChangeCard{}, err
	}
	if !baselineCommitMatchesDraft(f.BaselineCommit, f.MadeFrom) {
		return storedChangeCard{}, fmt.Errorf("change card %q baseline commit does not match its draft", label)
	}
	if f.SavedAt.IsZero() {
		return storedChangeCard{}, fmt.Errorf("change card %q has no saved time", label)
	}
	if err := validateSavedDesignUpdates(f); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q design updates: %w", label, err)
	}
	if err := validateSettledDecisions(f); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q settled decisions: %w", label, err)
	}
	record := storedChangeCard{
		card:                     card,
		owner:                    f.Owner,
		designCommit:             f.DesignCommit,
		designDeps:               maps.Clone(f.DesignDeps),
		dependencyReview:         f.DependencyReview,
		stories:                  stories,
		architecture:             f.Architecture,
		architectureDigest:       f.ArchitectureDigest,
		systemEval:               f.SystemEval,
		evaluation:               currentEvaluation,
		madeFrom:                 f.MadeFrom,
		baselineCommit:           f.BaselineCommit,
		baselineDesignCommit:     f.BaselineDesignCommit,
		baselineEval:             f.BaselineEval,
		baselineEvaluation:       evaluationBinding{ref: f.BaselineEvaluation},
		architectureReview:       f.ArchitectureReview,
		skepticStatus:            f.SkepticStatus,
		skepticPass:              f.SkepticPass,
		earlyAgreementReview:     f.EarlyAgreementReview,
		waivedReviewHistory:      f.WaivedReviewHistory,
		skepticFindings:          cloneSkepticFindings(f.SkepticFindings),
		deferredSkepticFindings:  cloneSkepticFindings(f.DeferredSkepticFindings),
		decisionAnswers:          cloneDecisionAnswers(f.DecisionAnswers),
		decisionChanges:          f.DecisionChanges,
		pendingOptionChecks:      maps.Clone(f.PendingOptionChecks),
		verifiedTransitions:      slices.Clone(f.VerifiedTransitions),
		revisionTargets:          cloneRevisionTargets(f.RevisionTargets),
		revisionOrder:            slices.Clone(f.RevisionOrder),
		draftSeq:                 f.DraftSeq,
		diagramLayouts:           cloneRawMessageMap(f.DiagramLayouts),
		agreedLayoutJSON:         string(f.AgreedDiagramLayout),
		designUpdates:            f.DesignUpdates,
		settledDecisions:         f.SettledDecisions,
		draftAgreements:          f.DraftAgreements,
		deferredProposalRevision: f.DeferredProposalRevision,
		architectureRepairs:      f.ArchitectureRepairs,
		designHistory:            f.DesignHistory,
		editableDocuments:        f.EditableDocuments,
		savedAt:                  f.SavedAt,
	}
	if err := record.validateAgreementAuthorizations(record.revisionInForce()); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q: %w", label, err)
	}
	if f.Proposed == nil {
		return withSavedAnswerDraft(label, record, f.AnswerDraft)
	}
	proposed := *f.Proposed
	f.Proposed = &proposed
	// A proposal waits only beside an agreed revision, and is itself an
	// unconfirmed revision of the same change with no confirmed_by or approval.
	if card.Status != StatusConfirmed {
		return storedChangeCard{}, fmt.Errorf("change card %q has a proposed revision beside an unconfirmed one", label)
	}
	if f.Proposed.Card == nil || f.Proposed.Card.ChangeID != card.ChangeID {
		return storedChangeCard{}, fmt.Errorf("change card %q has a proposed revision of another change", label)
	}
	if err := validateEvaluationFields(
		f.Proposed.SystemEval, f.Proposed.Evaluation, f.Proposed.BaselineEval, f.Proposed.BaselineEvaluation,
	); err != nil {
		return storedChangeCard{}, fmt.Errorf("proposed revision of change card %q: %w", label, err)
	}
	proposedEvaluation := evaluationBinding{ref: f.Proposed.Evaluation}
	if (f.Proposed.SystemEval != nil || f.Proposed.Evaluation != nil) && f.Proposed.SkepticPass.DraftSeq == 0 &&
		!proposedEvaluation.reviewable(f.Proposed.SystemEval) {
		if f.Proposed.SkepticStatus == skepticStatusPending || f.Proposed.SkepticStatus == skepticStatusRunning {
			f.Proposed.SkepticStatus = skepticStatusDidNotRun
		}
		delete(record.revisionTargets, f.Proposed.Card.RequestRevision)
		if len(record.revisionTargets) == 0 {
			record.revisionTargets = nil
		}
	}
	if err := validateRevisionMetadata(
		f.Proposed.Architecture, f.Proposed.ArchitectureDigest, f.Proposed.DesignCommit, f.Proposed.MadeFrom, f.Proposed.Evaluation,
	); err != nil {
		return storedChangeCard{}, fmt.Errorf("proposed revision metadata: %w", err)
	}
	if !baselineCommitMatchesDraft(f.Proposed.BaselineCommit, f.Proposed.MadeFrom) {
		return storedChangeCard{}, fmt.Errorf("proposed revision of %q baseline commit does not match its draft", label)
	}
	// The writer omits a shared baseline. Verify the proposal's provenance
	// before using the revision in force's saved evaluation.
	baselineCommit := f.Proposed.BaselineCommit
	baselineSource, baselineEval := f.Proposed.BaselineDesignCommit, f.Proposed.BaselineEval
	baselineReference := f.Proposed.BaselineEvaluation
	if baselineCommit == "" && record.baselineCommit != "" &&
		baselineCommitMatchesDraft(record.baselineCommit, f.Proposed.MadeFrom) {
		baselineCommit = record.baselineCommit
		baselineSource, baselineEval = record.baselineDesignCommit, record.baselineEval
		baselineReference = f.BaselineEvaluation
	}
	if err := f.Proposed.ArchitectureReview.validate(baselineCommit, f.Proposed.Card.Status); err != nil {
		return storedChangeCard{}, fmt.Errorf("proposed architecture review: %w", err)
	}
	proposal, proposalStories, err := decodeRevision(
		label, f.Owner, f.Proposed.Card, f.Proposed.DesignCommit, f.Proposed.DependencyReview, f.Proposed.DesignDeps,
		f.Proposed.Stories, f.Proposed.SkepticStatus, f.Proposed.SkepticFindings, f.Proposed.DecisionAnswers,
		f.Proposed.DecisionChanges,
		f.Proposed.ArchitectureReview.revisionIdentity(baselineCommit), f.Proposed.MadeFrom,
	)
	if err != nil {
		return storedChangeCard{}, fmt.Errorf("proposed revision: %w", err)
	}
	if proposal.Status != StatusNeedsConfirmation || len(proposal.Answers) > 0 ||
		proposal.ConfirmedBy != nil || proposal.Approval != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q has a proposed revision that is not awaiting confirmation", label)
	}
	record.proposed = &storedRevision{
		card:                 proposal,
		designCommit:         f.Proposed.DesignCommit,
		designDeps:           maps.Clone(f.Proposed.DesignDeps),
		dependencyReview:     f.Proposed.DependencyReview,
		stories:              proposalStories,
		architecture:         f.Proposed.Architecture,
		architectureDigest:   f.Proposed.ArchitectureDigest,
		systemEval:           f.Proposed.SystemEval,
		evaluation:           proposedEvaluation,
		madeFrom:             f.Proposed.MadeFrom,
		baselineCommit:       baselineCommit,
		baselineDesignCommit: baselineSource,
		baselineEval:         baselineEval,
		baselineEvaluation:   evaluationBinding{ref: baselineReference},
		architectureReview:   f.Proposed.ArchitectureReview,
		skepticStatus:        f.Proposed.SkepticStatus,
		skepticPass:          f.Proposed.SkepticPass,
		skepticFindings:      cloneSkepticFindings(f.Proposed.SkepticFindings),
		decisionAnswers:      cloneDecisionAnswers(f.Proposed.DecisionAnswers),
		pendingOptionChecks:  maps.Clone(f.Proposed.PendingOptionChecks),
		verifiedTransitions:  slices.Clone(f.Proposed.VerifiedTransitions),
		draftSeq:             f.Proposed.DraftSeq,
	}
	return withSavedAnswerDraft(label, record, f.AnswerDraft)
}
