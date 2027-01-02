// This file holds the control plane's Change Card store: what each card file
// says and which saved cards are valid. The records package reads and writes
// the files under a directory that one process at a time may use.

package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// unreadableChangeFile identifies a saved record within the store and why it failed to load.
	unreadableChangeFile struct {
		name string
		err  error
		// changeID is the Change Card's own ID when the card itself decoded
		// but its original brief did not. It stays empty when no readable
		// record established the ID: saved file and directory names are
		// hashes of the ID, never the ID itself.
		changeID string
		// withoutDesign says that only the submitted text of a request
		// without a saved design failed to load. No other request needs it.
		withoutDesign bool
	}

	// cardStore keeps every CP1 Change Card in its own file under one
	// directory, so cards outlive the process that wrote them. The files are
	// the only copy: each read decodes the file and each change replaces it.
	// Card and build calls hold ControlPlane.mu: its read lock for loads and
	// write lock for saves and for closing files. The open-build and made-from
	// records document their own locks.
	cardStore struct {
		// files reads and writes the card files and the evaluations they name,
		// and holds the lock that keeps other processes out. Every other record
		// in the directory also refuses reads and writes once files is closed.
		files *records.Store
		// dir is the directory of files. The control plane keeps its other
		// records there. Card and evaluation files go through files.
		dir string
		// assignmentsChanged coalesces notifications after design and build writes and verification
		// process transitions. Readers reload facts from their owners.
		assignmentsChanged chan struct{}
		// designInitMu serializes the first creation of the design repository.
		designInitMu sync.Mutex
		// syncAdoptionDir flushes dir once saveAdoption has renamed a new
		// repository setup record into it. It is syncDir; tests replace it to
		// fail only that flush.
		syncAdoptionDir func(dir string) error
		// syncBuildDir makes changes to the build record or Tester evidence
		// durable. Tests can fail the sync after the change is visible.
		syncBuildDir func(*os.File) error
		// buildsSaved is told each build record the store publishes,
		// including one whose directory sync then fails, so the report
		// checker can release the working copy of a report the record no
		// longer holds waiting. It does nothing until the checker starts. The
		// card lock guards it, as every caller of commitProjectBuilds holds
		// it.
		buildsSaved func(projectBuilds)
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
		// DependencyReview binds the exact changed file versions to RequestRevision.
		DependencyReview *savedDependencyReview `json:"dependency_review,omitempty"`
		// Stories holds the evaluated domain Stories adopted for this card
		// revision in declaration order.
		Stories []designeval.StorySummary `json:"stories"`
		// Architecture is the evaluated topology, absent together with DesignCommit
		// and MadeFrom until the Architect saves an evaluated design.
		Architecture *savedArchitecture `json:"architecture,omitempty"`
		// ArchitectureDigest names the draft whose topology is in Evaluation.
		ArchitectureDigest string `json:"architecture_digest,omitempty"`
		// SystemEval hands a new evaluation to the save, which stores it in its
		// own file and names it in Evaluation. The record never holds it.
		SystemEval *designeval.SystemEvaluation `json:"-"`
		// Evaluation names the saved evaluated design outside this record.
		Evaluation *evaluationReference `json:"evaluation,omitempty"`
		// MadeFrom keeps the revision's own provenance, independent of later drops.
		MadeFrom *madeFromSnapshot `json:"made_from,omitempty"`
		// BaselineCommit identifies the repository commit read when evaluating the draft's baseline.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit names the saved design from BaselineCommit, empty for a new system.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEval hands the evaluated baseline to the save, like SystemEval.
		BaselineEval *designeval.SystemEvaluation `json:"-"`
		// BaselineEvaluation names the saved evaluation of the committed baseline.
		BaselineEvaluation *evaluationReference `json:"baseline_evaluation,omitempty"`
		// ArchitectureReview binds the first feature's architecture evidence to this revision.
		ArchitectureReview *proposalArchitectureReview `json:"architecture_review,omitempty"`
		// SkepticStatus records the Skeptic review state of the revision in force.
		SkepticStatus string `json:"skeptic_status,omitempty"`
		// SkepticPass keeps the review identity and the receipt for its accepted report.
		SkepticPass savedSkepticPass `json:"skeptic_pass,omitzero"`
		// EarlyAgreementReview is the waived review for the agreed revision.
		EarlyAgreementReview savedEarlyAgreementReview `json:"early_agreement_review,omitzero"`
		// WaivedReviewHistory holds past waived occurrences keyed by review ID.
		WaivedReviewHistory map[string]savedEarlyAgreementReview `json:"waived_review_history,omitempty"`
		// SkepticFindings holds the server-owned Skeptic findings on the revision in force.
		SkepticFindings []*genhighbay.SkepticFinding `json:"skeptic_findings,omitempty"`
		// DeferredSkepticFindings carries late findings on superseded drafts
		// into the next proposal when the person already agreed to another draft.
		DeferredSkepticFindings []*genhighbay.SkepticFinding `json:"deferred_skeptic_findings,omitempty"`
		// DecisionAnswers holds the revision-bound Studio Decision answers on the revision in force.
		DecisionAnswers []*genhighbay.DecisionAnswerState `json:"decision_answers,omitempty"`
		// DecisionChanges states how the choices behind an agreement differ from those
		// of the requests it builds on. Only an agreement has it.
		DecisionChanges []savedDecisionChange `json:"decision_changes,omitempty"`
		// PendingOptionChecks maps decision_key to pre-answer Option expectations.
		PendingOptionChecks map[string]pendingDecisionOptionCheck `json:"pending_option_checks,omitempty"`
		// VerifiedTransitions holds chronological verified Decision transitions.
		VerifiedTransitions []designeval.VerifiedDecisionTransition `json:"verified_transitions,omitempty"`
		// RevisionTargets maps each 4-layer request_revision saved on this card to
		// its target_key -> fingerprint map for Skeptic carry-forward.
		RevisionTargets map[string]map[string]string `json:"revision_targets,omitempty"`
		// RevisionOrder lists saved versions in order. The waiting proposal's follow the agreed one.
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
		// SettledDecisions records the earlier choices behind agreed and declined versions.
		SettledDecisions []savedSettledDecision `json:"settled_decisions,omitempty"`
		// DraftAgreements names the agreements that settled drafts were made on.
		DraftAgreements []savedDraftAgreement `json:"draft_agreements,omitempty"`
		// DeferredProposalRevision removes that proposal's request from Needs you.
		DeferredProposalRevision string `json:"deferred_proposal_revision,omitempty"`
		// ArchitectureRepairs keeps the owner's exact choices and accepted continuations.
		ArchitectureRepairs []savedArchitectureRepair `json:"architecture_repairs,omitempty"`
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

	// proposedFile saves the evaluated facts and design of a waiting or historical revision.
	proposedFile struct {
		// Card is the revision the person read.
		Card *savedCard `json:"card"`
		// DesignCommit is the private Git commit containing the proposal's evaluated design.
		DesignCommit string `json:"design_commit,omitempty"`
		// DesignDeps maps each loaded design module to "<version_or_replace>#<sum>".
		DesignDeps map[string]string `json:"design_deps,omitempty"`
		// DependencyReview binds the exact changed file versions to RequestRevision.
		DependencyReview *savedDependencyReview `json:"dependency_review,omitempty"`
		// Stories holds the proposal's evaluated domain Stories.
		Stories []designeval.StorySummary `json:"stories"`
		// Architecture is the evaluated topology, absent together with DesignCommit
		// and MadeFrom until the Architect saves an evaluated design.
		Architecture *savedArchitecture `json:"architecture,omitempty"`
		// ArchitectureDigest names the draft whose topology is in Evaluation.
		ArchitectureDigest string `json:"architecture_digest,omitempty"`
		// SystemEval hands a new evaluation to the save, which stores it in its
		// own file and names it in Evaluation. The record never holds it.
		SystemEval *designeval.SystemEvaluation `json:"-"`
		// Evaluation names the saved evaluated design outside this record.
		Evaluation *evaluationReference `json:"evaluation,omitempty"`
		// MadeFrom keeps the revision's own provenance, independent of later drops.
		MadeFrom *madeFromSnapshot `json:"made_from,omitempty"`
		// BaselineCommit is omitted when the proposal shares the revision in
		// force's baseline or when there is no committed baseline.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit names the proposal's saved design when its project baseline differs.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEval hands the proposal's own evaluated baseline to the save,
		// like SystemEval, when BaselineCommit differs.
		BaselineEval *designeval.SystemEvaluation `json:"-"`
		// BaselineEvaluation names the saved evaluation of the committed baseline.
		BaselineEvaluation *evaluationReference `json:"baseline_evaluation,omitempty"`
		// ArchitectureReview records the exact evidence for this proposal or historical revision.
		ArchitectureReview *proposalArchitectureReview `json:"architecture_review,omitempty"`
		// SkepticStatus records the Skeptic review state of this proposed revision.
		SkepticStatus string `json:"skeptic_status,omitempty"`
		// SkepticPass is the independent review of this proposal.
		SkepticPass savedSkepticPass `json:"skeptic_pass,omitzero"`
		// SkepticFindings holds the server-owned Skeptic findings on this proposed revision.
		SkepticFindings []*genhighbay.SkepticFinding `json:"skeptic_findings,omitempty"`
		// DecisionAnswers holds the revision-bound Studio Decision answers on this proposed revision.
		DecisionAnswers []*genhighbay.DecisionAnswerState `json:"decision_answers,omitempty"`
		// DecisionChanges states how the choices behind an agreement differ from those
		// of the requests it builds on. Only an agreement has it.
		DecisionChanges []savedDecisionChange `json:"decision_changes,omitempty"`
		// PendingOptionChecks maps decision_key to pre-answer Option expectations.
		PendingOptionChecks map[string]pendingDecisionOptionCheck `json:"pending_option_checks,omitempty"`
		// VerifiedTransitions holds chronological verified Decision transitions up to this proposal.
		VerifiedTransitions []designeval.VerifiedDecisionTransition `json:"verified_transitions,omitempty"`
		// DraftSeq is the monotonic Architect draft sequence assigned when this
		// proposal was revised from .highbay-draft.
		DraftSeq uint64 `json:"draft_seq,omitempty"`
	}
)

var (
	// errNoOriginalBrief reports a saved request whose owner's submitted text
	// is not there.
	errNoOriginalBrief = errors.New("the Change Card has no original brief for its owner")
	// errNoBriefManifest reports a request folder that lost its text file.
	errNoBriefManifest = errors.New("a committed brief directory has no manifest")
	// cardFileDigestPattern matches a lowercase hex SHA-256 digest, such as a
	// request revision or the change ID hashed into a folder name.
	cardFileDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// openCardStore opens the card store in dir, which it creates when missing. It
// fails when another process already holds the directory's lock.
func openCardStore(dir string) (*cardStore, error) {
	files, err := records.Open(dir)
	if err != nil {
		return nil, err
	}
	return startCardStore(files), nil
}

// takeOverCardStore opens the card store in dir with held, the writer lock the
// server this process replaced through exec held. Every failure releases held.
func takeOverCardStore(dir string, held *CardsLock) (*cardStore, error) {
	files, err := records.Adopt(dir, held)
	if err != nil {
		return nil, err
	}
	return startCardStore(files), nil
}

// startCardStore serves the cards in files, which the store owns from here on.
func startCardStore(files *records.Store) *cardStore {
	return &cardStore{
		files: files, dir: files.Dir(), assignmentsChanged: make(chan struct{}, 1),
		syncAdoptionDir: syncDir, syncBuildDir: (*os.File).Sync, buildsSaved: func(projectBuilds) {},
	}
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

// load returns the saved card and its current evidence for a design reader.
func (s *cardStore) load(changeID string) (storedChangeCard, bool, error) {
	rec, found, err := s.loadWorkflow(changeID)
	if err != nil || !found {
		return rec, found, err
	}
	if err := s.readCurrentEvaluations(&rec); err != nil {
		return storedChangeCard{}, false, err
	}
	return rec, true, nil
}

// loadWorkflow reads the revision and assignment facts without loading
// the design body. False means that the requested card does not exist.
func (s *cardStore) loadWorkflow(changeID string) (storedChangeCard, bool, error) {
	data, found, err := s.files.ReadCard(changeID)
	if err != nil || !found {
		return storedChangeCard{}, false, err
	}
	rec, err := s.decodeStoredCard(changeID, records.CardFileName(changeID), true, data)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	return rec, true, nil
}

// baselineCommitMatchesDraft accepts drafts without a committed baseline.
// A pinned baseline must name a project commit the draft used.
func baselineCommitMatchesDraft(commit string, draft *madeFromSnapshot) bool {
	return commit == "" || (draft != nil && (commit == draft.projectCommit() || commit == draft.Start.ProjectCommit))
}

// decodeRevision turns one saved revision into its Change Card and Stories,
// checking its status and that it matches its own request_revision, which is
// the digest of its content, owner, design commit and saved agreement facts.
func decodeRevision(
	label, owner string,
	saved *savedCard,
	designCommit string,
	dependencyReview *savedDependencyReview,
	designDeps map[string]string,
	savedStories []designeval.StorySummary,
	skepticStatus string,
	skepticFindings []*genhighbay.SkepticFinding,
	decisionAnswers []*genhighbay.DecisionAnswerState,
	decisionChanges []savedDecisionChange,
	architecture *architectureRevisionIdentity, madeFrom *madeFromSnapshot,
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
		QuestionCarries:    saved.QuestionCarries,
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
	rev, err := computeCanonicalRevisionWithEvidence(
		card, owner, designCommit, designDeps, stories, decisionAnswers, decisionChanges,
		dependencyReview, architecture, madeFrom,
	)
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
// as its saved time, ignoring record.savedAt. An error leaves the previous
// card in place, except when it says that the new card is saved but may not
// survive a crash.
func (s *cardStore) save(record storedChangeCard) error {
	return s.saveAt(record, time.Now().UTC())
}

// saveAt publishes a card with the caller's edit time. Review startup retains
// the proposal's saved time while it records which review is owed or could start.
func (s *cardStore) saveAt(record storedChangeCard, savedAt time.Time) error {
	if !baselineCommitMatchesDraft(record.baselineCommit, record.madeFrom) {
		return fmt.Errorf("change card %q baseline commit does not match its draft", record.card.ChangeID)
	}
	if p := record.proposed; p != nil && !baselineCommitMatchesDraft(p.baselineCommit, p.madeFrom) {
		return fmt.Errorf("proposed revision of %q baseline commit does not match its draft", record.card.ChangeID)
	}
	file := cardFile{
		Card:                    savedCardOf(record.card),
		Owner:                   record.owner,
		DesignCommit:            record.designCommit,
		DesignDeps:              maps.Clone(record.designDeps),
		DependencyReview:        record.dependencyReview,
		Stories:                 persistedStories(record.card, record.stories),
		Architecture:            record.architecture,
		ArchitectureDigest:      record.architectureDigest,
		SystemEval:              record.systemEval,
		Evaluation:              record.evaluation.referenceFor(record.systemEval),
		MadeFrom:                record.madeFrom,
		BaselineCommit:          record.baselineCommit,
		BaselineDesignCommit:    record.baselineDesignCommit,
		BaselineEval:            record.baselineEval,
		BaselineEvaluation:      record.baselineEvaluation.referenceFor(record.baselineEval),
		ArchitectureReview:      record.architectureReview,
		SkepticStatus:           record.skepticStatus,
		SkepticPass:             record.skepticPass,
		EarlyAgreementReview:    record.earlyAgreementReview,
		WaivedReviewHistory:     record.waivedReviewHistory,
		SkepticFindings:         cloneSkepticFindings(record.skepticFindings),
		DeferredSkepticFindings: cloneSkepticFindings(record.deferredSkepticFindings),
		DecisionAnswers:         cloneDecisionAnswers(record.decisionAnswers),
		DecisionChanges:         record.decisionChanges,
		PendingOptionChecks:     maps.Clone(record.pendingOptionChecks),
		VerifiedTransitions:     slices.Clone(record.verifiedTransitions),
		RevisionTargets:         cloneRevisionTargets(record.revisionTargets),
		RevisionOrder:           slices.Clone(record.revisionOrder),
		DraftSeq:                record.draftSeq,
		DiagramLayouts:          cloneRawMessageMap(record.diagramLayouts),
		AgreedDiagramLayout:     json.RawMessage(record.agreedLayoutJSON),
		DesignUpdates:           record.designUpdates,
		SettledDecisions:        record.settledDecisions,
		DraftAgreements:         record.draftAgreements,
		ArchitectureRepairs:     record.architectureRepairs,
		DesignHistory:           record.designHistory,
		EditableDocuments:       record.editableDocuments,
		SavedAt:                 savedAt,
	}
	if record.proposalDeferred() {
		file.DeferredProposalRevision = record.deferredProposalRevision
	}
	if p := record.proposed; p != nil {
		file.Proposed = revisionFileOf(*p)
		if p.baselineCommit == record.baselineCommit {
			file.Proposed.BaselineCommit = ""
			file.Proposed.BaselineDesignCommit = ""
			file.Proposed.BaselineEval = nil
			file.Proposed.BaselineEvaluation = nil
		}
	}
	if a := record.answers; a != nil {
		file.AnswerDraft = &savedAnswerDraft{
			BaseRevision: a.baseRevision, Answers: a.answers, Earlier: a.earlier, Removals: a.removals,
			KeptExamples: a.keptExamples, ExampleAccepts: a.exampleAccepts,
			KeptPreserved: a.keptPreserved, PreservedAccepts: a.preservedAccepts,
		}
	}
	return s.saveCardFile(record.card.ChangeID, file)
}

// saveCardFile publishes workflow state only after every referenced evaluation
// is durable. Replacing the card file is the point of publication.
func (s *cardStore) saveCardFile(changeID string, file cardFile) error {
	if err := s.persistCardEvaluations(&file); err != nil {
		return fmt.Errorf("save evidence for change card %q: %w", changeID, err)
	}
	// Every evaluation now has its name in the file, so the save can refuse
	// what the next read would.
	if err := validateRevisionMetadata(
		file.Architecture, file.ArchitectureDigest, file.DesignCommit, file.MadeFrom, file.Evaluation,
	); err != nil {
		return fmt.Errorf("change card %q metadata: %w", changeID, err)
	}
	if p := file.Proposed; p != nil {
		if err := validateRevisionMetadata(
			p.Architecture, p.ArchitectureDigest, p.DesignCommit, p.MadeFrom, p.Evaluation,
		); err != nil {
			return fmt.Errorf("proposed revision metadata: %w", err)
		}
	}
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encode change card %q: %w", changeID, err)
	}
	return s.files.SaveCard(changeID, data)
}

// revisionFileOf stores the evaluated metadata beside a revision's commit.
func revisionFileOf(r storedRevision) *proposedFile {
	return &proposedFile{
		Card:                 savedCardOf(r.card),
		DesignCommit:         r.designCommit,
		DesignDeps:           r.designDeps,
		DependencyReview:     r.dependencyReview,
		Stories:              persistedStories(r.card, r.stories),
		Architecture:         r.architecture,
		ArchitectureDigest:   r.architectureDigest,
		SystemEval:           r.systemEval,
		Evaluation:           r.evaluation.referenceFor(r.systemEval),
		MadeFrom:             r.madeFrom,
		BaselineCommit:       r.baselineCommit,
		BaselineDesignCommit: r.baselineDesignCommit,
		BaselineEval:         r.baselineEval,
		BaselineEvaluation:   r.baselineEvaluation.referenceFor(r.baselineEval),
		ArchitectureReview:   r.architectureReview,
		SkepticStatus:        r.skepticStatus,
		SkepticPass:          r.skepticPass,
		SkepticFindings:      r.skepticFindings,
		DecisionAnswers:      r.decisionAnswers,
		DecisionChanges:      r.decisionChanges,
		PendingOptionChecks:  r.pendingOptionChecks,
		VerifiedTransitions:  r.verifiedTransitions,
		DraftSeq:             r.draftSeq,
	}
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
// file is validated with the same decoder as load, so one unreadable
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

// scan reads workflow from each card without opening design bodies. It collects
// each card's problems separately from a failure to read the store itself.
func (s *cardStore) scan() ([]storedChangeCard, []unreadableChangeFile, error) {
	names, err := s.files.CardFileNames()
	if err != nil {
		return nil, nil, err
	}
	var records []storedChangeCard
	var unreadable []unreadableChangeFile
	for _, name := range names {
		raw, err := s.files.ReadCardFile(name)
		if err != nil {
			unreadable = append(unreadable, unreadableChangeFile{name: name, err: fmt.Errorf("read saved card %s: %w", name, err)})
			continue
		}
		rec, err := s.decodeStoredCard(name, name, false, raw)
		if err == nil {
			err = s.checkCurrentEvidence(rec)
		}
		if err != nil {
			unreadable = append(unreadable, unreadableChangeFile{name: name, err: err})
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
	for _, rec := range records {
		if strings.TrimSpace(rec.designCommit) != "" ||
			(rec.proposed != nil && strings.TrimSpace(rec.proposed.designCommit) != "") {
			return true, nil
		}
	}
	return false, nil
}
