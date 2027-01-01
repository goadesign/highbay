// This file holds the control plane's Change Card store: one file per card
// under a directory that one process at a time may use.

package controlplane

import (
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

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// CardsLock is the writer lock of a project's card store, the lock that
	// lets one process at a time use a cards directory, held through an open
	// file. A project server that replaces itself through exec keeps it from
	// its control plane's close (ControlPlane.HandOverCardsLock) until the
	// build that replaces it opens the store with it (Options.CardsLock), so
	// the lock is never free in between: a highbay command that starts a
	// server only on a free card store starts none meanwhile.
	CardsLock struct {
		// file is the lock file whose open file description holds the lock.
		file *os.File
	}

	// unreadableChangeFile identifies a saved record within the store and why it failed to load.
	unreadableChangeFile struct {
		name string
		err  error
		// changeID is the Change Card's own ID when the card itself decoded
		// but its original brief did not. It stays empty when no readable
		// record established the ID: saved file and directory names are
		// hashes of the ID, never the ID itself.
		changeID string
	}

	// cardStore keeps every CP1 Change Card in its own file under one
	// directory, so cards outlive the process that wrote them. The files are
	// the only copy: each read decodes the file and each change replaces it.
	// One process at a time may use a directory; openCardStore holds an
	// exclusive lock on it until close. Card and build calls hold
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
		// SystemEval holds the previous format's inline evaluation.
		SystemEval *designeval.SystemEvaluation `json:"system_eval,omitempty"`
		// Evaluation names the saved evaluated design outside this record.
		Evaluation *evaluationReference `json:"evaluation,omitempty"`
		// MadeFrom keeps the revision's own provenance, independent of later drops.
		MadeFrom *madeFromSnapshot `json:"made_from,omitempty"`
		// BaselineCommit identifies the repository commit read when evaluating the draft's baseline.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit names the saved design from BaselineCommit, empty for a new system.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEval holds the evaluated 4-layer SystemEvaluation at BaselineCommit when available.
		BaselineEval *designeval.SystemEvaluation `json:"baseline_eval,omitempty"`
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
		// SystemEval holds the previous format's inline evaluation.
		SystemEval *designeval.SystemEvaluation `json:"system_eval,omitempty"`
		// Evaluation names the saved evaluated design outside this record.
		Evaluation *evaluationReference `json:"evaluation,omitempty"`
		// MadeFrom keeps the revision's own provenance, independent of later drops.
		MadeFrom *madeFromSnapshot `json:"made_from,omitempty"`
		// BaselineCommit is omitted when the proposal shares the revision in
		// force's baseline or when there is no committed baseline.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit names the proposal's saved design when its project baseline differs.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEval holds the proposal's own committed SystemEvaluation when BaselineCommit differs.
		BaselineEval *designeval.SystemEvaluation `json:"baseline_eval,omitempty"`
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

// InheritCardsLock takes over the card store's writer lock that the process
// this one replaced through exec held at descriptor fd (CardsLock.Inherit),
// and keeps programs this process starts from inheriting it. New confirms
// that it is the current lock of its cards directory before using it.
func InheritCardsLock(fd uintptr) (*CardsLock, error) {
	file := os.NewFile(fd, "cards lock")
	if file == nil {
		return nil, errors.New("the inherited cards directory lock is not an open descriptor")
	}
	syscall.CloseOnExec(int(fd))
	return &CardsLock{file: file}, nil
}

// Inherit lets the process that replaces this one through exec hold the
// lock: it clears close-on-exec on the lock's descriptor and returns the
// descriptor's number, which the caller names to the next process
// (InheritCardsLock). Call it only just before the exec, since every program
// this process starts afterwards inherits the descriptor too.
func (l *CardsLock) Inherit() (uintptr, error) {
	fd := l.file.Fd()
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return 0, fmt.Errorf("pass the cards directory lock on: %w", err)
	}
	return fd, nil
}

// Release gives the lock up, so another process may open the card store. A
// server that hands the lock over calls it when it does not become the
// build that replaces it.
func (l *CardsLock) Release() error {
	return releaseCardStoreWriterLock(l.file)
}

// confirm reports an error unless the lock is the writer lock of the cards
// directory dir as dir is now, held through this lock's descriptor: the
// directory may have been moved, or its lock file replaced, since the lock
// was passed on.
func (l *CardsLock) confirm(dir string) error {
	held, err := l.file.Stat()
	if err != nil {
		return fmt.Errorf("check the inherited cards directory lock: %w", err)
	}
	current, err := os.Lstat(filepath.Join(dir, "lock"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check the inherited cards directory lock: %w", err)
	}
	if err != nil || !held.Mode().IsRegular() || !os.SameFile(held, current) {
		return fmt.Errorf("the inherited lock is not the lock of cards directory %s", dir)
	}
	// The inherited open file description already holds the lock: taking it
	// again through the same description succeeds at once and confirms it.
	if err := syscall.Flock(int(l.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("hold the inherited cards directory lock: %w", err)
	}
	return nil
}

// openCardStore resolves dir to its physical path, creates dir (0700) when
// missing, and takes its lock. It fails when another process already holds the
// lock.
func openCardStore(dir string) (*cardStore, error) {
	physDir, err := cardStoreDir(dir)
	if err != nil {
		return nil, err
	}
	lock, busy, err := tryCardStoreWriterLock(physDir, os.O_CREATE)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, fmt.Errorf("cards directory %s is in use by another process", physDir)
	}
	return startCardStore(physDir, lock)
}

// takeOverCardStore opens the card store in dir with held, the writer lock
// the server this process replaced through exec held, once held proves to be
// the current lock of dir. Every failure releases held, which is then of no
// use to this process.
func takeOverCardStore(dir string, held *CardsLock) (*cardStore, error) {
	physDir, err := cardStoreDir(dir)
	if err == nil {
		err = held.confirm(physDir)
	}
	if err != nil {
		return nil, errors.Join(err, held.Release())
	}
	return startCardStore(physDir, held.file)
}

// cardStoreDir resolves dir to its physical path and creates it (0700) when
// missing.
func cardStoreDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("cards directory is required")
	}
	physDir, err := abspath.EvalMissing(dir)
	if err != nil {
		return "", fmt.Errorf("resolve cards directory: %w", err)
	}
	if err := os.MkdirAll(physDir, 0o700); err != nil {
		return "", fmt.Errorf("create cards directory: %w", err)
	}
	physDir, err = abspath.Eval(physDir)
	if err != nil {
		return "", fmt.Errorf("resolve created cards directory: %w", err)
	}
	return physDir, nil
}

// startCardStore serves the cards in physDir under lock, its held writer
// lock, which the store owns from here on.
func startCardStore(physDir string, lock *os.File) (*cardStore, error) {
	store := &cardStore{
		dir: physDir, lock: lock, assignmentsChanged: make(chan struct{}, 1),
		syncAdoptionDir: syncDir, syncBuildDir: (*os.File).Sync, buildsSaved: func(projectBuilds) {},
	}
	if err := store.convertInlineEvaluations(); err != nil {
		return nil, errors.Join(err, store.close())
	}
	return store, nil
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

// handOver closes the store as close does but keeps its writer lock held,
// and returns it for the server that replaces this process through exec.
// It returns nil when the store is already closed.
func (s *cardStore) handOver() *CardsLock {
	if s.lock == nil {
		return nil
	}
	lock := &CardsLock{file: s.lock}
	s.lock = nil
	return lock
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
	if s.lock == nil {
		return storedChangeCard{}, false, errCardsClosed
	}
	path := s.path(changeID)
	data, err := readCardRegularFileNoFollow(path)
	if errors.Is(err, fs.ErrNotExist) {
		return storedChangeCard{}, false, nil
	}
	if err != nil {
		return storedChangeCard{}, false, fmt.Errorf("read change card %q: %w", changeID, err)
	}
	rec, err := s.decodeStoredCard(changeID, filepath.Base(path), true, data)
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
		card, owner, designCommit, designDeps, stories, decisionAnswers, dependencyReview, architecture, madeFrom,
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
// as its saved time, ignoring record.savedAt. It writes and syncs
// the card to the directory's one staging file, then renames that over the
// card's file. Only one save runs at a time in a directory (the directory
// lock and ControlPlane.mu), so one staging file suffices; a save that
// crashed leaves it behind, unread, and the next save overwrites it. An
// error before the rename leaves the previous card in place. The rename
// publishes the new card; an error syncing the directory after it means the
// new card is in place but may not survive a crash, and the error says so.
func (s *cardStore) save(record storedChangeCard) error {
	return s.saveAt(record, time.Now().UTC())
}

// saveAt publishes a card with the caller's edit time. Review startup retains
// the proposal's saved time while it records which review is owed or could start.
func (s *cardStore) saveAt(record storedChangeCard, savedAt time.Time) error {
	if s.lock == nil {
		return errCardsClosed
	}
	if err := validateRevisionMetadata(
		record.architecture, record.architectureDigest, record.designCommit, record.madeFrom, record.evaluation.ref,
	); err != nil {
		return fmt.Errorf("change card %q metadata: %w", record.card.ChangeID, err)
	}
	if !baselineCommitMatchesDraft(record.baselineCommit, record.madeFrom) {
		return fmt.Errorf("change card %q baseline commit does not match its draft", record.card.ChangeID)
	}
	if p := record.proposed; p != nil {
		if err := validateRevisionMetadata(p.architecture, p.architectureDigest, p.designCommit, p.madeFrom, p.evaluation.ref); err != nil {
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
		PendingOptionChecks:     maps.Clone(record.pendingOptionChecks),
		VerifiedTransitions:     slices.Clone(record.verifiedTransitions),
		RevisionTargets:         cloneRevisionTargets(record.revisionTargets),
		RevisionOrder:           slices.Clone(record.revisionOrder),
		DraftSeq:                record.draftSeq,
		DiagramLayouts:          cloneRawMessageMap(record.diagramLayouts),
		AgreedDiagramLayout:     json.RawMessage(record.agreedLayoutJSON),
		DesignUpdates:           record.designUpdates,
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
// is durable. The existing atomic replacement is the point of publication.
func (s *cardStore) saveCardFile(changeID string, file cardFile) error {
	if err := s.persistCardEvaluations(&file); err != nil {
		return fmt.Errorf("save evidence for change card %q: %w", changeID, err)
	}
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encode change card %q: %w", changeID, err)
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
		err = os.Rename(staging, s.path(changeID))
	}
	if err != nil {
		return fmt.Errorf("save change card %q: %w", changeID, err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("change card %q is saved but may not survive a crash: %w", changeID, err)
	}
	return nil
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

// isHexCardFilename reports whether name is <64 lowercase hex>.json.
func isHexCardFilename(name string) bool {
	return strings.HasSuffix(name, ".json") && cardFileDigestPattern.MatchString(strings.TrimSuffix(name, ".json"))
}

// readCardRegularFileNoFollow reads path without following symlinks and
// requires a regular file.
func readCardRegularFileNoFollow(path string) ([]byte, error) {
	f, err := openCardRegularFileNoFollow(path)
	if err != nil {
		return nil, err
	}
	raw, readErr := io.ReadAll(f)
	return raw, errors.Join(readErr, f.Close())
}

// openCardRegularFileNoFollow opens a regular card for a streaming conversion.
func openCardRegularFileNoFollow(path string) (*os.File, error) {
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
	return f, nil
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
