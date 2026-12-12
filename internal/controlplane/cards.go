// This file holds the control plane's Change Card store: one file per card
// under a directory that one process at a time may use.

package controlplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// savedEarlyAgreementReview links the agreed revision to the review that
	// was still pending when the person accepted the proposal.
	savedEarlyAgreementReview struct {
		// ProposalRevision is the exact request revision the Skeptic reviewed.
		ProposalRevision string `json:"proposal_revision"`
		// ReportDigest is empty until the late report arrives, including a
		// report with no findings.
		ReportDigest string `json:"report_digest,omitempty"`
		// Findings is the evidence received in that report.
		Findings []*genhighbay.SkepticFinding `json:"findings,omitempty"`
	}

	// unreadableChangeFile identifies a saved record within the store and why it failed to load.
	unreadableChangeFile struct {
		name string
		err  error
	}

	// cardStore keeps every CP1 Change Card in its own file under one
	// directory, so cards outlive the process that wrote them. The files are
	// the only copy: each read decodes the file and each change replaces it.
	// One process at a time may use a directory; openCardStore holds an
	// exclusive lock on it until close. Card and legacy build calls hold
	// ControlPlane.mu: its read lock for loads and write lock for saves and
	// close. The open-build and made-from records document their own locks.
	cardStore struct {
		// dir holds one <hex sha256(change_id)>.json file per card.
		dir string
		// assignmentsChanged coalesces notifications after design and build writes and verification
		// process transitions. Readers reload facts from their owners.
		assignmentsChanged chan struct{}
		// designInitMu serializes the first creation of the design repository.
		designInitMu sync.Mutex
		// lock is the open lock file whose flock keeps other processes out.
		// close sets it to nil; the store then refuses to read or write, so
		// a request still running when the lock is released cannot write to
		// a directory another process may now hold.
		lock *os.File
	}

	// savedCard is the on-disk JSON representation of one Change Card. It
	// excludes the response-only UnverifiedApproval field.
	savedCard struct {
		// ChangeID is the Change Card identifier.
		ChangeID string
		// Status is the checkpoint status ("needs_confirmation" or "confirmed").
		Status string
		// Prompt is the change's complete feature request as this revision
		// states it.
		Prompt string
		// RevisionNote says what a revise_change revision changed and why; nil
		// on a card propose_change made and on revisions saved before notes
		// were recorded, which keeps their files unchanged. It is saved with
		// the revision but is not part of RequestRevision, so revisions with
		// the same content keep one digest.
		RevisionNote *string `json:",omitempty"`
		// Summary is the plain-English summary of requested behavior.
		Summary string
		// Ambiguities lists surfaced domain questions.
		Ambiguities []*genhighbay.AmbiguityQuestion
		// Answers maps each ambiguity question ID to its confirmed answer.
		Answers map[string]string
		// QuestionCarries preserves the prior answers shown beside Story options.
		QuestionCarries []*genhighbay.QuestionCarry `json:"question_carries,omitempty"`
		// Examples lists concrete examples mapped to evaluator checks.
		Examples []*genhighbay.AcceptanceExample
		// PreservedBehaviors lists contract invariants preserved by this change.
		PreservedBehaviors []string
		// BasedOn records the ordered earlier agreements this revision implements.
		BasedOn []changeRevision `json:"based_on"`
		// ConfirmedBy is the project owner whose user session confirmed the card.
		ConfirmedBy *string
		// RequestRevision is the SHA-256 digest of the canonical versioned card.
		RequestRevision string
		// Approval is the recorded Checkpoint 5 promotion approval for this revision.
		Approval *savedApproval
	}

	// savedApproval is the on-disk JSON representation of one recorded
	// Checkpoint 5 approval. It keeps the exact untagged field names saved
	// cards have always used and excludes the derived TestSource union.
	savedApproval struct {
		// ApprovedBy is the user who approved the result.
		ApprovedBy string
		// TargetID and RunID identify the accepted target and its selected passed run.
		TargetID genhighbay.BuildTargetID
		RunID    string
		// Agreements names exactly what the owner approved together.
		Agreements []*genhighbay.AgreedChangeSummary
		// TestSource records what ran so saved approval can be read without its report.
		TestSource verify.TestsSource
		// ReportDigest is the SHA-256 digest of the approved verification report.
		ReportDigest string
		// CandidateCommit is the candidate commit the report was checked against.
		CandidateCommit string
		// SuiteID is the suite identifier the tests at SuiteCommit declared.
		SuiteID string
		// SuiteCommit is the commit of the tests the report ran.
		SuiteCommit string
		// Environment is the dependency profile the tests at SuiteCommit declared.
		Environment string
		// Artifacts maps each candidate binary name to its measured SHA-256 digest.
		Artifacts map[string]string
		// ScenarioCount is the number of declared scenarios in the report.
		ScenarioCount int
	}

	// cardFile is the saved form of one card. Saved cards that do not match
	// this schema stop the calls that read them rather than being skipped.
	cardFile struct {
		// Card is the revision in force.
		Card *savedCard `json:"card"`
		// Owner is the authenticated principal that created the card.
		Owner string `json:"owner"`
		// DesignCommit is the private Git commit containing the evaluated design.
		DesignCommit string `json:"design_commit,omitempty"`
		// DesignDeps maps each loaded design module to "<version_or_replace>#<sum>",
		// included in request_revision when non-empty.
		DesignDeps map[string]string `json:"design_deps,omitempty"`
		// Stories holds the evaluated domain Stories adopted for this card
		// revision in declaration order.
		Stories []designeval.StorySummary `json:"stories"`
		// Architecture is the evaluated topology, absent together with DesignCommit
		// and MadeFrom on cards written before snapshot metadata was recorded.
		Architecture *savedArchitecture `json:"architecture,omitempty"`
		// SystemEval holds the evaluated 4-layer SystemEvaluation snapshot.
		SystemEval *designeval.SystemEvaluation `json:"system_eval,omitempty"`
		// MadeFrom keeps the revision's own provenance, independent of later drops.
		MadeFrom *madeFromSnapshot `json:"made_from,omitempty"`
		// BaselineCommit identifies the repository commit read when evaluating the draft's baseline.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit names the saved design from BaselineCommit, empty for a new system.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEval holds the evaluated 4-layer SystemEvaluation at BaselineCommit when available.
		BaselineEval *designeval.SystemEvaluation `json:"baseline_eval,omitempty"`
		// SkepticStatus records the Skeptic review state of the revision in force.
		SkepticStatus string `json:"skeptic_status,omitempty"`
		// SkepticPass keeps the review identity and the receipt for its accepted report.
		SkepticPass savedSkepticPass `json:"skeptic_pass,omitzero"`
		// EarlyAgreementReview is the waived review for the agreed revision.
		EarlyAgreementReview savedEarlyAgreementReview `json:"early_agreement_review,omitzero"`
		// SkepticFindings holds the server-owned Skeptic findings on the revision in force.
		SkepticFindings []*genhighbay.SkepticFinding `json:"skeptic_findings,omitempty"`
		// DeferredSkepticFindings carries late findings on superseded drafts
		// into the next proposal when the person already agreed to another draft.
		DeferredSkepticFindings []*genhighbay.SkepticFinding `json:"deferred_skeptic_findings,omitempty"`
		// DecisionAnswers holds the revision-bound Studio Decision answers on the revision in force.
		DecisionAnswers []*genhighbay.DecisionAnswerState `json:"decision_answers,omitempty"`
		// PendingOptionChecks maps decision_key to pre-answer Option expectations.
		PendingOptionChecks map[string]pendingDecisionOptionCheck `json:"pending_option_checks,omitempty"`
		// VerifiedTransitions holds chronological verified Decision transitions.
		VerifiedTransitions []designeval.VerifiedDecisionTransition `json:"verified_transitions,omitempty"`
		// RevisionTargets maps each 4-layer request_revision saved on this card to
		// its target_key -> fingerprint map for Skeptic carry-forward.
		RevisionTargets map[string]map[string]string `json:"revision_targets,omitempty"`
		// RevisionOrder records saved request_revisions in chronological order.
		RevisionOrder []string `json:"revision_order,omitempty"`
		// DraftSeq is the monotonic Architect draft sequence assigned when this
		// revision was proposed or revised from .highbay-draft.
		DraftSeq uint64 `json:"draft_seq,omitempty"`
		// DiagramLayouts maps C4 view_key to saved ViewLayout JSON objects.
		DiagramLayouts map[string]json.RawMessage `json:"diagram_layouts,omitempty"`
		// AgreedDiagramLayout is the complete arrangement captured with the agreement.
		AgreedDiagramLayout json.RawMessage `json:"agreed_diagram_layout,omitempty"`
		// DesignUpdates records accepted edits and their current status.
		DesignUpdates []savedDesignUpdate `json:"design_updates,omitempty"`
		// DeferredProposalRevision removes that proposal's request from Needs you.
		DeferredProposalRevision string `json:"deferred_proposal_revision,omitempty"`
		// DesignHistory pins prior IDs to their evaluated designs.
		DesignHistory map[string]savedHistoricalDesign `json:"design_history,omitempty"`
		// EditableDocuments records the accepted base of each editor copy.
		EditableDocuments map[string]editableDesignCopy `json:"editable_documents,omitempty"`
		// SavedAt is when save last wrote the file. It sits outside Card so
		// request_revision never covers it: saving the same content again
		// keeps the revision and moves only this time.
		SavedAt time.Time `json:"saved_at"`
		// Proposed is the revision the guide proposed beside a confirmed Card,
		// absent otherwise. It is checked against its own request_revision.
		Proposed *proposedFile `json:"proposed,omitempty"`
		// AnswerDraft holds the answers the user chose on the latest revision
		// and has not confirmed, absent when there are none. No
		// request_revision covers it.
		AnswerDraft *savedAnswerDraft `json:"answer_draft,omitempty"`
	}

	// savedAnswerDraft is the saved form of an answerDraft.
	savedAnswerDraft struct {
		// BaseRevision is the request_revision the answers were chosen on,
		// always the change's latest revision.
		BaseRevision string `json:"base_revision"`
		// Answers maps that revision's question IDs to the user's answer.
		Answers map[string]string `json:"answers"`
		// Earlier holds draft choices the current proposal changes or removes.
		Earlier []earlierDraftAnswer `json:"earlier,omitempty"`
		// Removals binds authorized removals to the current proposal.
		Removals []string `json:"removals,omitempty"`
	}

	// proposedFile saves the evaluated facts and design of a waiting or historical revision.
	proposedFile struct {
		// Card is the revision the person read.
		Card *savedCard `json:"card"`
		// DesignCommit is the private Git commit containing the proposal's evaluated design.
		DesignCommit string `json:"design_commit,omitempty"`
		// DesignDeps maps each loaded design module to "<version_or_replace>#<sum>".
		DesignDeps map[string]string `json:"design_deps,omitempty"`
		// Stories holds the proposal's evaluated domain Stories.
		Stories []designeval.StorySummary `json:"stories"`
		// Architecture is the evaluated topology, absent together with DesignCommit
		// and MadeFrom on cards written before snapshot metadata was recorded.
		Architecture *savedArchitecture `json:"architecture,omitempty"`
		// SystemEval holds the proposal's evaluated 4-layer SystemEvaluation snapshot.
		SystemEval *designeval.SystemEvaluation `json:"system_eval,omitempty"`
		// MadeFrom keeps the revision's own provenance, independent of later drops.
		MadeFrom *madeFromSnapshot `json:"made_from,omitempty"`
		// BaselineCommit is saved here only when the proposal uses a different
		// project commit from the revision in force.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit names the proposal's saved design when its project baseline differs.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEval holds the proposal's own committed SystemEvaluation when BaselineCommit differs.
		BaselineEval *designeval.SystemEvaluation `json:"baseline_eval,omitempty"`
		// SkepticStatus records the Skeptic review state of this proposed revision.
		SkepticStatus string `json:"skeptic_status,omitempty"`
		// SkepticPass is the independent review of this proposal.
		SkepticPass savedSkepticPass `json:"skeptic_pass,omitzero"`
		// SkepticFindings holds the server-owned Skeptic findings on this proposed revision.
		SkepticFindings []*genhighbay.SkepticFinding `json:"skeptic_findings,omitempty"`
		// DecisionAnswers holds the revision-bound Studio Decision answers on this proposed revision.
		DecisionAnswers []*genhighbay.DecisionAnswerState `json:"decision_answers,omitempty"`
		// PendingOptionChecks maps decision_key to pre-answer Option expectations.
		PendingOptionChecks map[string]pendingDecisionOptionCheck `json:"pending_option_checks,omitempty"`
		// VerifiedTransitions holds chronological verified Decision transitions up to this proposal.
		VerifiedTransitions []designeval.VerifiedDecisionTransition `json:"verified_transitions,omitempty"`
		// DraftSeq is the monotonic Architect draft sequence assigned when this
		// proposal was revised from .highbay-draft.
		DraftSeq uint64 `json:"draft_seq,omitempty"`
	}
)

const (
	// stagingFile is the name, inside a cards directory, of the file each save
	// writes before renaming it over the card's file. load opens only the hashed
	// path of the card it is asked for, so this file is never read.
	stagingFile = "pending"
)

var (
	// errCardsClosed reports a request that reached the card store after the
	// control plane was closed.
	errCardsClosed = errors.New("control plane is closed")
	// cardFileDigestPattern matches the 64-character lowercase hex digest of a
	// saved Change Card filename.
	cardFileDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// openCardStore resolves dir to its physical path, creates dir (0700) when
// missing, and takes its lock. It fails when another process already holds the
// lock.
func openCardStore(dir string) (*cardStore, error) {
	if dir == "" {
		return nil, errors.New("cards directory is required")
	}
	physDir, err := abspath.EvalMissing(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve cards directory: %w", err)
	}
	if err := os.MkdirAll(physDir, 0o700); err != nil {
		return nil, fmt.Errorf("create cards directory: %w", err)
	}
	physDir, err = abspath.Eval(physDir)
	if err != nil {
		return nil, fmt.Errorf("resolve created cards directory: %w", err)
	}
	lock, busy, err := tryCardStoreWriterLock(physDir, os.O_CREATE)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, fmt.Errorf("cards directory %s is in use by another process", physDir)
	}
	return &cardStore{dir: physDir, lock: lock, assignmentsChanged: make(chan struct{}, 1)}, nil
}

// syncDir flushes dir's entries so a completed rename survives a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	return errors.Join(err, d.Close())
}

// close releases the directory lock. Closing a closed store does nothing.
func (s *cardStore) close() error {
	if s.lock == nil {
		return nil
	}
	// A child between fork and exec can still hold a duplicate descriptor.
	// The store owns the lock lifetime, so release it before closing our copy.
	err := releaseCardStoreWriterLock(s.lock)
	s.lock = nil
	return err
}

// load returns the saved card for changeID, or false when none was saved. A
// card file that cannot be read or decoded is an error.
func (s *cardStore) load(changeID string) (storedChangeCard, bool, error) {
	if s.lock == nil {
		return storedChangeCard{}, false, errCardsClosed
	}
	data, err := os.ReadFile(s.path(changeID))
	if errors.Is(err, fs.ErrNotExist) {
		return storedChangeCard{}, false, nil
	}
	if err != nil {
		return storedChangeCard{}, false, fmt.Errorf("read change card %q: %w", changeID, err)
	}
	rec, err := decodeCardBytes(changeID, filepath.Base(s.path(changeID)), true, data)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	return rec, true, nil
}

// decodeCardBytes strictly decodes and validates a saved cardFile payload. When
// requireExactID is true, f.Card.ChangeID must equal label; otherwise label is
// the card filename and f.Card.ChangeID must hash to fileName.
func decodeCardBytes(label, fileName string, requireExactID bool, data []byte) (storedChangeCard, error) {
	var f cardFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return storedChangeCard{}, fmt.Errorf("decode change card %q: %w", label, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return storedChangeCard{}, fmt.Errorf("decode change card %q: trailing data", label)
	}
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
	if f.SystemEval != nil && !isCompleteStudioDraft(f.SystemEval) {
		if f.SkepticStatus == skepticStatusPending || f.SkepticStatus == skepticStatusRunning {
			f.SkepticStatus = skepticStatusDidNotRun
		}
		delete(f.RevisionTargets, f.Card.RequestRevision)
		if len(f.RevisionTargets) == 0 {
			f.RevisionTargets = nil
		}
	}
	if err := validateRevisionMetadata(f.Architecture, f.DesignCommit, f.MadeFrom); err != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q metadata: %w", label, err)
	}
	card, stories, err := decodeRevision(
		label, f.Owner, f.Card, f.DesignCommit, f.DesignDeps, f.Stories,
		f.SkepticStatus, f.SkepticFindings,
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
	record := storedChangeCard{
		card:                     card,
		owner:                    f.Owner,
		designCommit:             f.DesignCommit,
		designDeps:               maps.Clone(f.DesignDeps),
		stories:                  stories,
		architecture:             f.Architecture,
		systemEval:               f.SystemEval,
		madeFrom:                 f.MadeFrom,
		baselineCommit:           f.BaselineCommit,
		baselineDesignCommit:     f.BaselineDesignCommit,
		baselineEval:             f.BaselineEval,
		skepticStatus:            f.SkepticStatus,
		skepticPass:              f.SkepticPass,
		earlyAgreementReview:     f.EarlyAgreementReview,
		skepticFindings:          cloneSkepticFindings(f.SkepticFindings),
		deferredSkepticFindings:  cloneSkepticFindings(f.DeferredSkepticFindings),
		decisionAnswers:          cloneDecisionAnswers(f.DecisionAnswers),
		pendingOptionChecks:      maps.Clone(f.PendingOptionChecks),
		verifiedTransitions:      slices.Clone(f.VerifiedTransitions),
		revisionTargets:          cloneRevisionTargets(f.RevisionTargets),
		revisionOrder:            slices.Clone(f.RevisionOrder),
		draftSeq:                 f.DraftSeq,
		diagramLayouts:           cloneRawMessageMap(f.DiagramLayouts),
		agreedLayoutJSON:         string(f.AgreedDiagramLayout),
		designUpdates:            f.DesignUpdates,
		deferredProposalRevision: f.DeferredProposalRevision,
		designHistory:            f.DesignHistory,
		editableDocuments:        f.EditableDocuments,
		savedAt:                  f.SavedAt,
	}
	if f.Proposed == nil {
		return withSavedAnswerDraft(label, record, f.AnswerDraft)
	}
	// A proposal waits only beside an agreed revision, and is itself an
	// unconfirmed revision of the same change with no confirmed_by or approval.
	if card.Status != StatusConfirmed {
		return storedChangeCard{}, fmt.Errorf("change card %q has a proposed revision beside an unconfirmed one", label)
	}
	if f.Proposed.Card == nil || f.Proposed.Card.ChangeID != card.ChangeID {
		return storedChangeCard{}, fmt.Errorf("change card %q has a proposed revision of another change", label)
	}
	if f.Proposed.SystemEval != nil && !isCompleteStudioDraft(f.Proposed.SystemEval) {
		if f.Proposed.SkepticStatus == skepticStatusPending || f.Proposed.SkepticStatus == skepticStatusRunning {
			f.Proposed.SkepticStatus = skepticStatusDidNotRun
		}
		delete(record.revisionTargets, f.Proposed.Card.RequestRevision)
		if len(record.revisionTargets) == 0 {
			record.revisionTargets = nil
		}
	}
	if err := validateRevisionMetadata(f.Proposed.Architecture, f.Proposed.DesignCommit, f.Proposed.MadeFrom); err != nil {
		return storedChangeCard{}, fmt.Errorf("proposed revision metadata: %w", err)
	}
	proposal, proposalStories, err := decodeRevision(
		label, f.Owner, f.Proposed.Card, f.Proposed.DesignCommit, f.Proposed.DesignDeps,
		f.Proposed.Stories, f.Proposed.SkepticStatus, f.Proposed.SkepticFindings,
	)
	if err != nil {
		return storedChangeCard{}, fmt.Errorf("proposed revision: %w", err)
	}
	if proposal.Status != StatusNeedsConfirmation || len(proposal.Answers) > 0 ||
		proposal.ConfirmedBy != nil || proposal.Approval != nil {
		return storedChangeCard{}, fmt.Errorf("change card %q has a proposed revision that is not awaiting confirmation", label)
	}
	if !baselineCommitMatchesDraft(f.Proposed.BaselineCommit, f.Proposed.MadeFrom) {
		return storedChangeCard{}, fmt.Errorf("proposed revision of %q baseline commit does not match its draft", label)
	}
	baselineCommit := f.Proposed.BaselineCommit
	baselineSource, baselineEval := f.Proposed.BaselineDesignCommit, f.Proposed.BaselineEval
	if baselineCommit == "" && record.baselineCommit != "" &&
		baselineCommitMatchesDraft(record.baselineCommit, f.Proposed.MadeFrom) {
		baselineCommit = record.baselineCommit
		baselineSource, baselineEval = record.baselineDesignCommit, record.baselineEval
	}
	record.proposed = &storedRevision{
		card:                 proposal,
		designCommit:         f.Proposed.DesignCommit,
		designDeps:           maps.Clone(f.Proposed.DesignDeps),
		stories:              proposalStories,
		architecture:         f.Proposed.Architecture,
		systemEval:           f.Proposed.SystemEval,
		madeFrom:             f.Proposed.MadeFrom,
		baselineCommit:       baselineCommit,
		baselineDesignCommit: baselineSource,
		baselineEval:         baselineEval,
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

// baselineCommitMatchesDraft accepts omitted metadata from older cards.
// A pinned baseline must name the exact project commit the draft reconciled.
func baselineCommitMatchesDraft(commit string, draft *madeFromSnapshot) bool {
	return commit == "" || (draft != nil && (commit == draft.projectCommit() || commit == draft.Start.ProjectCommit))
}

// withSavedAnswerDraft returns record with the answers saved beside it, after
// checking that they belong to its latest revision: they name that revision,
// answer only its questions, and none is blank.
func withSavedAnswerDraft(
	label string, record storedChangeCard, saved *savedAnswerDraft,
) (storedChangeCard, error) {
	if saved == nil {
		return record, nil
	}
	latest := record.latest().card
	if saved.BaseRevision != latest.RequestRevision || len(saved.Answers)+len(saved.Earlier)+len(saved.Removals) == 0 {
		return storedChangeCard{}, fmt.Errorf("change card %q has recorded answers that are not for its latest revision", label)
	}
	for id, answer := range saved.Answers {
		if questionByID(latest.Ambiguities, id) == nil || strings.TrimSpace(answer) == "" {
			return storedChangeCard{}, fmt.Errorf("change card %q has a recorded answer its latest revision does not ask for", label)
		}
	}
	for _, previous := range saved.Earlier {
		if previous.Question == nil || previous.Source.ChangeID != latest.ChangeID ||
			!cardFileDigestPattern.MatchString(previous.Source.RequestRevision) ||
			!acceptsAnswer(previous.Question, previous.Answer) || saved.Answers[previous.Question.ID] != "" ||
			earlierQuestionChange(previous.Question, questionByID(latest.Ambiguities, previous.Question.ID), previous.Answer) == "" {
			return storedChangeCard{}, fmt.Errorf("change card %q has an invalid earlier question answer", label)
		}
	}
	for _, updateID := range saved.Removals {
		update := record.designUpdate(updateID)
		if update == nil || update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplied {
			return storedChangeCard{}, fmt.Errorf("change card %q has an unrecorded removal response", label)
		}
		choice, ok := update.Item.Input.AsResolveQuestionAnswer()
		if !ok || choice.Response.Kind() != genhighbay.QuestionAnswerResponseKindRemove {
			return storedChangeCard{}, fmt.Errorf("change card %q has an invalid removal response", label)
		}
	}
	record.answers = &answerDraft{
		baseRevision: saved.BaseRevision, answers: saved.Answers, earlier: saved.Earlier, removals: saved.Removals,
	}
	return record, nil
}

// decodeRevision turns one saved revision into its Change Card and Stories,
// checking its status and that it matches its own request_revision, which is
// the digest of its content, owner, design commit, and any transitive DesignDeps.
func decodeRevision(
	label, owner string,
	saved *savedCard,
	designCommit string,
	designDeps map[string]string,
	savedStories []designeval.StorySummary,
	skepticStatus string,
	skepticFindings []*genhighbay.SkepticFinding,
) (*genhighbay.ChangeCard, []designeval.StorySummary, error) {
	stories := cloneStorySummaries(savedStories)
	card := &genhighbay.ChangeCard{
		ChangeID:           saved.ChangeID,
		Status:             saved.Status,
		Prompt:             saved.Prompt,
		RevisionNote:       saved.RevisionNote,
		Summary:            saved.Summary,
		Ambiguities:        saved.Ambiguities,
		Answers:            saved.Answers,
		QuestionCarries:    nonNilSlice(saved.QuestionCarries),
		Examples:           saved.Examples,
		PreservedBehaviors: saved.PreservedBehaviors,
		BasedOn:            revisionReferences(saved.BasedOn),
		Stories:            storySummaryItemsOrNil(stories),
		ConfirmedBy:        saved.ConfirmedBy,
		RequestRevision:    saved.RequestRevision,
		Approval:           approvalItemOf(saved.Approval),
	}
	if skepticStatus != "" {
		s := skepticStatus
		card.SkepticStatus = &s
	}
	if len(skepticFindings) > 0 || skepticStatus != "" {
		card.SkepticFindings = cloneSkepticFindings(skepticFindings)
		if card.SkepticFindings == nil {
			card.SkepticFindings = []*genhighbay.SkepticFinding{}
		}
	}
	if card.Status != StatusNeedsConfirmation && card.Status != StatusConfirmed {
		return nil, nil, fmt.Errorf("change card %q has unknown status %q", label, card.Status)
	}
	if err := validateSavedQuestionCarries(saved.ChangeID, saved.QuestionCarries); err != nil {
		return nil, nil, fmt.Errorf("change card %q: %w", label, err)
	}
	if err := validateDesignPredecessors(saved.ChangeID, saved.BasedOn); err != nil {
		return nil, nil, fmt.Errorf("change card %q has invalid earlier agreements: %w", label, err)
	}
	rev, err := computeCanonicalRevisionWithDeps(card, owner, designCommit, designDeps)
	if err != nil {
		return nil, nil, err
	}
	if rev != card.RequestRevision {
		return nil, nil, fmt.Errorf("change card %q does not match its request_revision", label)
	}
	return card, stories, nil
}

// save replaces the saved change for record.card.ChangeID, its revision in
// force and any proposal beside it, in one file, and records the current time
// as its saved time, ignoring record.savedAt. It writes and syncs
// the card to the directory's one staging file, then renames that over the
// card's file. Only one save runs at a time in a directory (the directory
// lock and ControlPlane.mu), so one staging file suffices; a save that
// crashed leaves it behind, unread, and the next save overwrites it. An
// error before the rename leaves the previous card in place. The rename
// publishes the new card; an error syncing the directory after it means the
// new card is in place but may not survive a crash, and the error says so.
func (s *cardStore) save(record storedChangeCard) error {
	if s.lock == nil {
		return errCardsClosed
	}
	if err := validateRevisionMetadata(record.architecture, record.designCommit, record.madeFrom); err != nil {
		return fmt.Errorf("change card %q metadata: %w", record.card.ChangeID, err)
	}
	if !baselineCommitMatchesDraft(record.baselineCommit, record.madeFrom) {
		return fmt.Errorf("change card %q baseline commit does not match its draft", record.card.ChangeID)
	}
	if p := record.proposed; p != nil {
		if err := validateRevisionMetadata(p.architecture, p.designCommit, p.madeFrom); err != nil {
			return fmt.Errorf("proposed revision metadata: %w", err)
		}
		if !baselineCommitMatchesDraft(p.baselineCommit, p.madeFrom) {
			return fmt.Errorf("proposed revision of %q baseline commit does not match its draft", record.card.ChangeID)
		}
	}
	file := cardFile{
		Card:                    savedCardOf(record.card),
		Owner:                   record.owner,
		DesignCommit:            record.designCommit,
		DesignDeps:              maps.Clone(record.designDeps),
		Stories:                 persistedStories(record.card, record.stories),
		Architecture:            record.architecture,
		SystemEval:              record.systemEval,
		MadeFrom:                record.madeFrom,
		BaselineCommit:          record.baselineCommit,
		BaselineDesignCommit:    record.baselineDesignCommit,
		BaselineEval:            record.baselineEval,
		SkepticStatus:           record.skepticStatus,
		SkepticPass:             record.skepticPass,
		EarlyAgreementReview:    record.earlyAgreementReview,
		SkepticFindings:         cloneSkepticFindings(record.skepticFindings),
		DeferredSkepticFindings: cloneSkepticFindings(record.deferredSkepticFindings),
		DecisionAnswers:         cloneDecisionAnswers(record.decisionAnswers),
		PendingOptionChecks:     maps.Clone(record.pendingOptionChecks),
		VerifiedTransitions:     slices.Clone(record.verifiedTransitions),
		RevisionTargets:         cloneRevisionTargets(record.revisionTargets),
		RevisionOrder:           slices.Clone(record.revisionOrder),
		DraftSeq:                record.draftSeq,
		DiagramLayouts:          cloneRawMessageMap(record.diagramLayouts),
		AgreedDiagramLayout:     json.RawMessage(record.agreedLayoutJSON),
		DesignUpdates:           record.designUpdates,
		DesignHistory:           record.designHistory,
		EditableDocuments:       record.editableDocuments,
		SavedAt:                 time.Now().UTC(),
	}
	if latest := record.latest().card; latest.Status == StatusNeedsConfirmation && latest.RequestRevision == record.deferredProposalRevision {
		file.DeferredProposalRevision = record.deferredProposalRevision
	}
	if p := record.proposed; p != nil {
		file.Proposed = revisionFileOf(*p)
		if p.baselineCommit == record.baselineCommit {
			file.Proposed.BaselineCommit = ""
			file.Proposed.BaselineDesignCommit = ""
			file.Proposed.BaselineEval = nil
		}
	}
	if a := record.answers; a != nil {
		file.AnswerDraft = &savedAnswerDraft{
			BaseRevision: a.baseRevision, Answers: a.answers, Earlier: a.earlier, Removals: a.removals,
		}
	}
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encode change card %q: %w", record.card.ChangeID, err)
	}
	staging := filepath.Join(s.dir, stagingFile)
	// O_NOFOLLOW: a link planted at the staging name must not redirect the
	// write to another file.
	f, err := os.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err == nil {
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		err = os.Rename(staging, s.path(record.card.ChangeID))
	}
	if err != nil {
		return fmt.Errorf("save change card %q: %w", record.card.ChangeID, err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("change card %q is saved but may not survive a crash: %w", record.card.ChangeID, err)
	}
	return nil
}

// revisionFileOf stores the evaluated metadata beside a revision's commit.
func revisionFileOf(r storedRevision) *proposedFile {
	return &proposedFile{
		Card:                 savedCardOf(r.card),
		DesignCommit:         r.designCommit,
		DesignDeps:           r.designDeps,
		Stories:              persistedStories(r.card, r.stories),
		Architecture:         r.architecture,
		SystemEval:           r.systemEval,
		MadeFrom:             r.madeFrom,
		BaselineCommit:       r.baselineCommit,
		BaselineDesignCommit: r.baselineDesignCommit,
		BaselineEval:         r.baselineEval,
		SkepticStatus:        r.skepticStatus,
		SkepticPass:          r.skepticPass,
		SkepticFindings:      r.skepticFindings,
		DecisionAnswers:      r.decisionAnswers,
		PendingOptionChecks:  r.pendingOptionChecks,
		VerifiedTransitions:  r.verifiedTransitions,
		DraftSeq:             r.draftSeq,
	}
}

// path names changeID's card file. Hashing the ID keeps any change_id inside
// the directory.
func (s *cardStore) path(changeID string) string {
	sum := sha256.Sum256([]byte(changeID))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:])+".json")
}

// savedCardOf is card's saved form, without the response-only
// UnverifiedApproval and ProposedRevision fields.
func savedCardOf(card *genhighbay.ChangeCard) *savedCard {
	return &savedCard{
		ChangeID:           card.ChangeID,
		Status:             card.Status,
		Prompt:             card.Prompt,
		RevisionNote:       card.RevisionNote,
		Summary:            card.Summary,
		Ambiguities:        card.Ambiguities,
		Answers:            card.Answers,
		QuestionCarries:    card.QuestionCarries,
		Examples:           card.Examples,
		PreservedBehaviors: card.PreservedBehaviors,
		BasedOn:            changeRevisions(card.BasedOn),
		ConfirmedBy:        card.ConfirmedBy,
		RequestRevision:    card.RequestRevision,
		Approval:           savedApprovalOf(card.Approval),
	}
}

// approvalItemOf converts a stored approval into an PromotionApproval without
// TestSource, which currentCard derives when the approval is read.
func approvalItemOf(saved *savedApproval) *genhighbay.PromotionApproval {
	if saved == nil {
		return nil
	}
	artifacts := maps.Clone(saved.Artifacts)
	if artifacts == nil {
		artifacts = map[string]string{}
	}
	return &genhighbay.PromotionApproval{
		ApprovedBy:      saved.ApprovedBy,
		TargetID:        saved.TargetID,
		RunID:           saved.RunID,
		Agreements:      saved.Agreements,
		TestSource:      approvalTestSource(saved.TestSource, saved.SuiteCommit),
		ReportDigest:    saved.ReportDigest,
		CandidateCommit: saved.CandidateCommit,
		SuiteID:         saved.SuiteID,
		SuiteCommit:     saved.SuiteCommit,
		Environment:     saved.Environment,
		Artifacts:       artifacts,
		ScenarioCount:   saved.ScenarioCount,
	}
}

// savedApprovalOf converts an PromotionApproval into its on-disk form without the
// derived TestSource union.
func savedApprovalOf(item *genhighbay.PromotionApproval) *savedApproval {
	if item == nil {
		return nil
	}
	source := verify.TestsEvaluator
	if _, written := item.TestSource.AsWrittenTests(); written {
		source = verify.TestsWritten
	}
	return &savedApproval{
		TestSource:      source,
		ApprovedBy:      item.ApprovedBy,
		TargetID:        item.TargetID,
		RunID:           item.RunID,
		Agreements:      item.Agreements,
		ReportDigest:    item.ReportDigest,
		CandidateCommit: item.CandidateCommit,
		SuiteID:         item.SuiteID,
		SuiteCommit:     item.SuiteCommit,
		Environment:     item.Environment,
		Artifacts:       maps.Clone(item.Artifacts),
		ScenarioCount:   item.ScenarioCount,
	}
}

// persistedStories returns the Stories saved with card: stories, or the
// card's own Stories when stories is empty.
func persistedStories(card *genhighbay.ChangeCard, stories []designeval.StorySummary) []designeval.StorySummary {
	out := cloneStorySummaries(stories)
	if len(out) == 0 && len(card.Stories) > 0 {
		out = canonicalStorySummariesFromItems(card.Stories)
	}
	return out
}

// all returns every saved card in s in directory order. Every saved card
// file is validated with the same strict decoder as load, so one unreadable
// card fails the call rather than being skipped.
func (s *cardStore) all() ([]storedChangeCard, error) {
	records, unreadable, err := s.scan()
	if err != nil {
		return nil, err
	}
	if len(unreadable) > 0 {
		return nil, unreadable[0].err
	}
	return records, nil
}

// scan uses the strict card decoder for each file, collecting every per-file
// problem separately from a failure to read the store itself.
func (s *cardStore) scan() ([]storedChangeCard, []unreadableChangeFile, error) {
	if s.lock == nil {
		return nil, nil, errCardsClosed
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, nil, fmt.Errorf("read cards directory: %w", err)
	}
	var records []storedChangeCard
	var unreadable []unreadableChangeFile
	for _, entry := range entries {
		name := entry.Name()
		if !isHexCardFilename(name) {
			continue
		}
		raw, err := readCardRegularFileNoFollow(filepath.Join(s.dir, name))
		if err != nil {
			unreadable = append(unreadable, unreadableChangeFile{name, fmt.Errorf("read saved card %s: %w", name, err)})
			continue
		}
		rec, err := decodeCardBytes(name, name, false, raw)
		if err != nil {
			unreadable = append(unreadable, unreadableChangeFile{name, err})
			continue
		}
		records = append(records, rec)
	}
	return records, unreadable, nil
}

// hasWorkspaceCardsWithFiles reports whether any saved change in s captured
// existing workspace design files (a non-empty design_commit), which decides
// whether init_project may still lay down a fresh workspace. A waiting
// proposal counts like the revision in force: adopting it binds the change to
// the files it recorded. Changes proposed in an empty workspace before
// init_project have an empty design_commit and do not block initialization.
func (s *cardStore) hasWorkspaceCardsWithFiles() (bool, error) {
	records, err := s.all()
	if err != nil {
		return false, err
	}
	return hasSavedWorkspaceDesign(records), nil
}

// hasSavedWorkspaceDesign reports an evaluated design in readable cards. An
// intent-only card can exist before initialization and proves no design setup.
func hasSavedWorkspaceDesign(records []storedChangeCard) bool {
	for _, rec := range records {
		if strings.TrimSpace(rec.designCommit) != "" ||
			(rec.proposed != nil && strings.TrimSpace(rec.proposed.designCommit) != "") {
			return true
		}
	}
	return false
}

// isHexCardFilename reports whether name is <64 lowercase hex>.json.
func isHexCardFilename(name string) bool {
	return strings.HasSuffix(name, ".json") && cardFileDigestPattern.MatchString(strings.TrimSuffix(name, ".json"))
}

// readCardRegularFileNoFollow reads path without following symlinks and
// requires a regular file.
func readCardRegularFileNoFollow(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	raw, readErr := io.ReadAll(f)
	return raw, errors.Join(readErr, f.Close())
}

// CardStoreInUse probes the writer lock without creating a store or reading any cards.
// The caller must serialize start decisions separately. The lock proves liveness.
func CardStoreInUse(dir string) (bool, error) {
	lock, busy, err := tryCardStoreWriterLock(dir, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || busy {
		return busy, err
	}
	return false, releaseCardStoreWriterLock(lock)
}

// WithIdleCardStore calls use while holding the card-store writer lock in a
// private project directory. It creates a missing lock before use so a server
// starting its first card store must compete for the same lock. A busy lock
// skips use and returns false.
func WithIdleCardStore(dir string, use func() error) (idle bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create cards directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(owner.Uid) != os.Geteuid() || info.Mode().Perm() != 0o700 {
		return false, fmt.Errorf("cards directory %s must be a private directory owned by this account", dir)
	}
	lock, busy, err := tryCardStoreWriterLock(dir, os.O_CREATE)
	if err != nil || busy {
		return false, err
	}
	defer func() { err = errors.Join(err, releaseCardStoreWriterLock(lock)) }()
	return true, use()
}

// tryCardStoreWriterLock takes an exclusive lock on the currently published
// inode. When a project directory has been moved, an open descriptor to its
// previous lock cannot admit another writer at the original path.
func tryCardStoreWriterLock(dir string, creationFlag int) (*os.File, bool, error) {
	path := filepath.Join(dir, "lock")
	lock, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|creationFlag, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open cards directory lock: %w", err)
	}
	info, err := lock.Stat()
	if err != nil {
		return nil, false, errors.Join(err, lock.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, false, errors.Join(
			fmt.Errorf("cards directory %s has a non-regular lock", dir), lock.Close())
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, true, lock.Close()
		}
		return nil, false, errors.Join(fmt.Errorf("lock cards directory: %w", err), lock.Close())
	}
	current, err := os.Lstat(path)
	if err != nil {
		return nil, false, errors.Join(err, releaseCardStoreWriterLock(lock))
	}
	if !os.SameFile(info, current) {
		return nil, false, errors.Join(
			fmt.Errorf("cards directory %s changed during lock acquisition", dir), releaseCardStoreWriterLock(lock))
	}
	return lock, false, nil
}

// releaseCardStoreWriterLock unlocks the shared descriptor and closes this copy.
func releaseCardStoreWriterLock(lock *os.File) error {
	return errors.Join(syscall.Flock(int(lock.Fd()), syscall.LOCK_UN), lock.Close())
}
