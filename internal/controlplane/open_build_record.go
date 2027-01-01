// This file owns the numbered project-wide build record introduced by builder copies.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"golang.org/x/sys/unix"
)

type (
	// projectBuilds saves build membership and set-aside agreements together.
	// The project can have set-aside agreements before it opens a build. Each
	// request has at most one, which stops counting once a newer one replaces it.
	projectBuilds struct {
		Current  *buildFile       `json:"current,omitempty"`
		SetAside []buildAgreement `json:"set_aside,omitempty"`
		Finished []finishedBuild  `json:"finished,omitempty"`
		// TesterCheck owns the single Tester copy, even if a report or build
		// replaced the one that started the operation.
		TesterCheck *testerCheckOperation `json:"tester_check,omitempty"`
		// CopyUpdates hold checkouts independently of the builds that started them.
		CopyUpdates []workingCopyUpdate `json:"copy_updates,omitempty"`
		// Startup holds the project's approval across numbered builds.
		Startup serviceStartupRecord `json:"startup,omitzero"`
		// retiredMergeReview names the private objects to release after this close becomes durable.
		retiredMergeReview string
	}

	// finishedBuild keeps the build's exact targets and closure after a new
	// build opens or all its agreements leave. Git owns its retained branches.
	finishedBuild struct {
		Number    int           `json:"number"`
		ChangeID  string        `json:"change_id"`
		StartedAt time.Time     `json:"started_at"`
		Targets   []buildTarget `json:"targets"`
		Merge     *buildMerge   `json:"merge,omitempty"`
		// ChecksOnly records the worker mode in older saved builds. It
		// identifies the landed mode only if the build had a single target.
		ChecksOnly bool `json:"checks_only,omitempty"`
		// Builders records the exact recipients of a closed Builder assignment.
		Builders *closedBuilderWork `json:"builders,omitempty"`
		// TestWriterState and the fields after it snapshot the test writer
		// cycle at finish, so a later work read can still name its terminal
		// outcome (accepted, dropped or replaced). Empty on builds that
		// never had a test writer.
		TestWriterState    string `json:"test_writer_state,omitempty"`
		TestWriterRevision string `json:"test_writer_revision,omitempty"`
		TestWriterReport   int    `json:"test_writer_report,omitempty"`
		TestWriterRead     bool   `json:"test_writer_read,omitempty"`
		// TestWriterOutcomeRead mirrors the open build's OutcomeRead.
		TestWriterOutcomeRead bool      `json:"test_writer_outcome_read,omitempty"`
		TestWriterCheckedAt   time.Time `json:"test_writer_checked_at,omitempty"`
		TestWriterCommit      string    `json:"test_writer_commit,omitempty"`
		TestWriterReason      string    `json:"test_writer_reason,omitempty"`
		TestWriterStep        string    `json:"test_writer_step,omitempty"`
	}

	// closedBuilderWork retains the identity and delivery state of a build's
	// last Builder assignment when the project starts another build.
	closedBuilderWork struct {
		// Revision is the exact agreement the Builders were working from.
		Revision string `json:"revision"`
		// Handles names only Builders recorded on the build at closure.
		Handles []string `json:"handles"`
		// Read names the Builders who already received the terminal outcome.
		Read []string `json:"read,omitempty"`
	}

	// buildMerge identifies the exact passed result that reached Git. A merge
	// Highbay performed also records the branch and commit where it landed.
	buildMerge struct {
		TargetID      string                   `json:"target_id"`
		RunID         string                   `json:"run_id"`
		ReviewID      genhighbay.MergeReviewID `json:"review_id,omitempty"`
		Landing       *genhighbay.BranchCommit `json:"landing,omitempty"`
		DesignDocPath string                   `json:"design_doc_path,omitempty"`
		// ChecksOnly records whether the exact passed target was proved
		// to have no service changes. Earlier receipts lack this field.
		ChecksOnly *bool `json:"checks_only,omitempty"`
	}

	// mergeAttempt records a prepared result the owner authorized before Git
	// wrote anything. A divergent outcome stays open for the owner's recovery.
	mergeAttempt struct {
		// ReviewID identifies the exact owner decision these Git writes apply.
		ReviewID genhighbay.MergeReviewID `json:"review_id,omitempty"`
		// TargetID and RunID identify the exact eligible verification.
		TargetID string `json:"target_id"`
		RunID    string `json:"run_id"`
		// Branch and BaseCommit identify the reviewed destination.
		Branch     string `json:"branch"`
		BaseCommit string `json:"base_commit"`
		// Tree is the complete expected set of files after integration.
		Tree string `json:"tree"`
		// DesignDocPath is present when the result includes a system design document.
		DesignDocPath string `json:"design_doc_path,omitempty"`
		// Unconfirmed records a known refusal that did not restore the checkout.
		Unconfirmed bool `json:"unconfirmed,omitempty"`
	}

	// buildFile is the project's numbered build, including a snapshot of
	// the agreed revision.
	buildFile struct {
		// startup holds the project-owned decision read alongside this build.
		startup serviceStartupRecord
		// ChangeID and RequestRevision identify the change and agreed revision built.
		ChangeID        string `json:"change_id"`
		RequestRevision string `json:"request_revision"`
		// StartedAt distinguishes repeated starts of the same numbered build.
		StartedAt time.Time `json:"started_at"`
		// Roles is the exact builder-only or builder-and-test-writer choice at start.
		Roles string `json:"roles"`
		// Stories and DesignCommit pin the agreed inputs when the build starts.
		Stories      []designeval.StorySummary `json:"stories"`
		DesignCommit string                    `json:"design_commit"`
		// Answers, Examples and PreservedBehaviors are the terms tests must respect.
		Answers            []*genhighbay.ConfirmedAnswer   `json:"answers"`
		Examples           []*genhighbay.AcceptanceExample `json:"examples"`
		PreservedBehaviors []string                        `json:"preserved_behaviors"`
		// Builder and TestWriter retain assignment reads and the current verdict.
		Builder    builderAssignment    `json:"builder"`
		TestWriter testWriterAssignment `json:"test_writer"`
		// ReportNumber distinguishes test reports within this start.
		ReportNumber int `json:"report_number"`
		// Number names this build's highbay/build-N and highbay/tests-N branches.
		Number int `json:"number"`
		// Targets are the build's generated targets in publication order.
		Targets []publishedBuildTarget `json:"targets,omitempty"`
		// MergeAttempt prevents a partial Highbay write from looking like a
		// completed manual merge when the build is reopened.
		MergeAttempt *mergeAttempt `json:"merge_attempt,omitempty"`
		// PendingTargets keeps accepted targets in order before branch writes.
		PendingTargets []buildTargetTransition `json:"pending_targets,omitempty"`
		// TargetSetup is the saved preparation state of the accepted target.
		TargetSetup buildTargetSetup `json:"target_setup,omitzero"`
		// Paused preserves the current build while stopping its work admission.
		Paused bool `json:"paused,omitempty"`
		// Base is the project commit from which this build's branches begin.
		Base string `json:"base"`
		// MadeFrom is the immutable provenance evaluated with the agreed design.
		MadeFrom madeFromSnapshot `json:"made_from"`
		// AttemptID uniquely identifies this Studio build attempt across base_generation updates.
		AttemptID string `json:"attempt_id,omitempty"`
		// BaseGeneration is the active 0-indexed highbay/base-<n>-g<k> generation.
		BaseGeneration int `json:"base_generation,omitempty"`
		// BaseCommits maps each committed base generation k to its Git commit ID.
		BaseCommits map[int]string `json:"base_commits,omitempty"`
		// PendingBaseGen records an in-flight g<k+1> manifest update before its Git
		// commit and slice transitions finalize, reconciled on server startup.
		PendingBaseGen *pendingBaseGeneration `json:"pending_base_gen,omitempty"`
		// DesignDeps holds the agreed transitive design dependency graph verified
		// invariant across base_generation updates.
		DesignDeps map[string]string `json:"design_deps,omitempty"`
		// WorkerSlots maps each registered Studio Builder worker slot (0 or 1..4) to its Chorus handle.
		WorkerSlots []savedBuilderWorkerSlot `json:"worker_slots,omitempty"`
		// CopyReviews holds owner requests, or resumed notices awaiting a Builder read.
		CopyReviews []builderCopyReview `json:"copy_reviews,omitempty"`
		// TesterCopyReview holds the current target's single Tester copy review.
		TesterCopyReview *workingCopyReview `json:"tester_copy_review,omitempty"`
		// Slices holds the ordered service-slice queue and verification proofs for a Studio build.
		Slices []sliceAssignment `json:"slices,omitempty"`
		// AssembledCommit is the combined candidate commit on refs/heads/highbay/build-<n>
		// once every slice is verified at BaseGeneration (or BaseCommits[0] on TestWriterOnly).
		AssembledCommit string `json:"assembled_commit,omitempty"`
		// AutoVerifyFailure records why automatic verification failed to start
		// on AssembledCommit so the Build screen can surface recovery. Cleared
		// when verification starts or when AssembledCommit changes.
		AutoVerifyFailure *autoVerifyFailure `json:"auto_verify_failure,omitempty"`
		// LastRepairedRunID records the failed verification run ID that last
		// reopened checked Studio slices for repair so reopening occurs once per failed run.
		LastRepairedRunID string `json:"last_repaired_run_id,omitempty"`
		// TestWriterOnly marks a Studio build where |S| == 0 and only Flows or Examples changed.
		TestWriterOnly bool `json:"test_writer_only,omitempty"`
	}

	// autoVerifyFailure records a failed automatic verification start pinned to
	// the exact assembled candidate commit that could not begin verifying.
	autoVerifyFailure struct {
		AssembledCommit string    `json:"assembled_commit"`
		Reason          string    `json:"reason"`
		FailedAt        time.Time `json:"failed_at"`
	}

	// pendingBaseGeneration records validated manifests before Git publication
	// so startup can finish moving the open build to the new base.
	pendingBaseGeneration struct {
		// Generation is the target k+1 base generation number.
		Generation int `json:"generation"`
		// Target pins the accepted build inputs while the manifests are published.
		Target *buildTarget `json:"target,omitempty"`
		// GoMod is the tidied root go.mod text for Generation.
		GoMod string `json:"go_mod"`
		// GoSum is the tidied root go.sum text for Generation.
		GoSum string `json:"go_sum,omitempty"`
	}

	// savedBuilderWorkerSlot binds a numbered Builder copy slot to its registered handle.
	savedBuilderWorkerSlot struct {
		// Slot is 0 for .highbay-build or 1..4 for .highbay-build-1..4.
		Slot int `json:"slot"`
		// Handle is the registered Chorus/MCP caller ID owning Slot.
		Handle string `json:"handle"`
	}

	// sliceAssignment tracks one affected service slice in a Studio build.
	sliceAssignment struct {
		// ServiceKey names the service in the agreed design.
		ServiceKey string `json:"service_key"`
		// State is "queued", "active", "needs_changes", or "checked".
		State string `json:"state"`
		// WorkerSlot is -1 while queued, 0 for single-worker .highbay-build, or 1..4.
		WorkerSlot int `json:"worker_slot"`
		// WorkerHandle is the Chorus handle of the Builder worker assigned to this slice.
		WorkerHandle string `json:"worker_handle,omitempty"`
		// BaseGeneration names the editing base while working, or the checked base when finished.
		BaseGeneration int `json:"base_generation"`
		// PendingBaseGen names the newer base the editing branch still needs to join.
		PendingBaseGen *int `json:"pending_base_gen,omitempty"`
		// Read records whether the assigned Builder read this slice assignment at BaseGeneration.
		Read bool `json:"read"`
		// SliceCommit is the verified Git commit when State is "checked".
		SliceCommit string `json:"slice_commit,omitempty"`
		// SourceBranch holds the editing commit and base when the checked
		// work has moved to a newer base and the editing branch has stayed.
		SourceBranch *checkedSliceSource `json:"source_branch,omitempty"`
		// TreeDigest is the Git tree OID of SliceCommit when State is "checked".
		TreeDigest string `json:"tree_digest,omitempty"`
		// ProofDigest binds (AttemptID, BaseGeneration, ServiceKey, SliceCommit, TreeDigest, OpID).
		ProofDigest string `json:"proof_digest,omitempty"`
		// FindingCount counts findings from carrying this slice onto a new base.
		FindingCount int `json:"finding_count"`
		// Findings retains the carry findings until a clean check seals the slice.
		Findings []string `json:"findings,omitempty"`
		// LatestCheckFailure holds the latest failed check_project on this assignment.
		LatestCheckFailure *sliceCheckFailure `json:"latest_check_failure,omitempty"`
		// ConflictPaths keeps the paths Git refused to carry to the current target.
		ConflictPaths []string `json:"conflict_paths,omitempty"`
		// RepairNoticeKind retains NoticeVerificationRepair or NoticeVerificationHoldout
		// when verification failure reopens this slice so sibling Builders still receive
		// the exact repair/holdout notice even if another slot reopened the build first.
		RepairNoticeKind string `json:"repair_notice_kind,omitempty"`
		// LastCheckPassed and LastCheckAt record the latest check_project on this slice.
		LastCheckPassed *bool      `json:"last_check_passed,omitempty"`
		LastCheckAt     *time.Time `json:"last_check_at,omitempty"`
	}

	// checkedSliceSource identifies the original editing branch state for a carried check.
	checkedSliceSource struct {
		// Commit is the exact editing commit that supplied the checked work.
		Commit string `json:"commit"`
		// BaseGeneration is the base Highbay had recorded for that commit.
		BaseGeneration int `json:"base_generation"`
	}

	// sliceCheckFailure records the bounded message and total findings of a
	// failed local check. A retry replaces it and a passing check clears it.
	sliceCheckFailure struct {
		// Count includes all issues found by the check, even when the message is clipped.
		Count int `json:"count"`
		// Message is the bounded summary returned to the Builder on its next read.
		Message string `json:"message"`
	}

	// testWriterAssignment derives its folder from the numbered build,
	// rather than storing a path from an older checkout.
	testWriterAssignment struct {
		// State selects exactly the verdict fields permitted below.
		State string `json:"state"`
		// Read records delivery of the current assignment material or verdict.
		// Finishing confirmation issues the assignment again with Read false.
		Read bool `json:"read"`
		// OutcomeRead records that a dropped or could_not_run outcome of
		// this cycle was already served, so repeat reads wait for the next
		// news instead of serving that outcome again at once. It is kept
		// apart from Read: reading the assignment material is not reading
		// the drop or verdict that followed it.
		OutcomeRead bool `json:"outcome_read"`
		// Findings is nonempty exactly when State is needs_changes.
		Findings []string `json:"findings"`
		// Commit identifies accepted tests exactly when State is accepted.
		Commit string `json:"commit"`
		// CoverageStatements belong to this report, retained for correction
		// and exposed to the user as accepted only in the accepted state.
		CoverageStatements []*genhighbay.TestCoverageStatement `json:"coverage_statements,omitempty"`
		// Reason records why a stopped check could not run. Step is saved for
		// a report's could_not_run; confirmation states derive the next step
		// from State. A preparation failure (could_not_run at report 0) saves
		// Repair instead and derives its step on every read
		// (testerCheckReading.next); a preparation failure that still has a
		// saved Step was saved by a Highbay version before v0.5.0.
		Reason string `json:"reason,omitzero"`
		Step   string `json:"step,omitzero"`
		// Repair is what the project needs before a failed preparation is
		// tried again: one of the preparationRepair values, set exactly on a
		// preparation failure this version saved.
		Repair string `json:"repair,omitzero"`
		// Attempt counts the owner's requests to prepare the tests again on
		// the build's current target: 0 for the first preparation. It is
		// kept on the verdict that attempt saved, so a request names exactly
		// one failure, and it is part of the Tester's notice generation.
		// The new-target reset clears it with the rest of the assignment.
		Attempt int `json:"attempt,omitzero"`
		// CheckedAt records when Highbay determined the report's verdict.
		CheckedAt time.Time `json:"checked_at,omitzero"`
	}

	// testerTarget names the published target a Tester assignment answers
	// to: the target's ID and the base its tests start from. Two targets can
	// share a base while adding different agreements, so a read or a report
	// compares both. A build without published targets has an empty ID.
	testerTarget struct {
		id   string
		base string
	}
)

const (
	// openBuildRecordFile is excluded from the card store's hashed-card enumeration.
	openBuildRecordFile = "build.json"
	// openBuildStagingFile is not shared with cards, provenance or version text.
	openBuildStagingFile = "pending-open-build"
)

// CurrentBaseCommit returns the generated build base, or the source commit
// while the initial target is preparing.
func (b buildFile) CurrentBaseCommit() string {
	if c := b.BaseCommits[b.BaseGeneration]; c != "" {
		return c
	}
	return b.Base
}

// UnmarshalJSON requires an explicit editing base even when the generation is zero.
func (s *checkedSliceSource) UnmarshalJSON(data []byte) error {
	var source struct {
		Commit         string `json:"commit"`
		BaseGeneration *int   `json:"base_generation"`
	}
	if err := json.Unmarshal(data, &source); err != nil {
		return err
	}
	if source.BaseGeneration == nil {
		return errors.New("a checked slice source_branch requires base_generation")
	}
	*s = checkedSliceSource{Commit: source.Commit, BaseGeneration: *source.BaseGeneration}
	return nil
}

// decodeOpenBuild rejects trailing data and inconsistent build
// states before publishing it to any caller.
func decodeOpenBuild(data []byte) (buildFile, error) {
	var saved buildFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&saved); err != nil {
		return buildFile{}, fmt.Errorf("decode open build: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return buildFile{}, errors.New("decode open build: trailing data")
	}
	if err := validateOpenBuild(saved); err != nil {
		return buildFile{}, err
	}
	if err := validateStoredCoverageShape(saved); err != nil {
		return buildFile{}, err
	}
	if err := validateBuildTargets(saved); err != nil {
		return buildFile{}, err
	}
	return saved, nil
}

// validateOpenBuild checks the numbered build, its provenance, and the
// Tester verdict before a stored record can drive work.
func validateOpenBuild(saved buildFile) error {
	if saved.ChangeID == "" || saved.RequestRevision == "" || saved.StartedAt.IsZero() {
		return errors.New("open build has no change, revision or start time")
	}
	if saved.Number < 1 || !commitIDPattern.MatchString(saved.Base) {
		return errors.New("open build has no positive number or valid base commit")
	}
	if !isDesignCommit(saved.DesignCommit) {
		return errors.New("open build has no valid agreed design commit")
	}
	if err := validateMadeFromSnapshot(saved.MadeFrom); err != nil {
		return fmt.Errorf("open build: %w", err)
	}
	if saved.ReportNumber < 0 {
		return errors.New("open build has a negative report number")
	}
	if saved.Roles != buildRolesBuilderOnly && saved.Roles != buildRolesBuilderAndTestWriter &&
		saved.Roles != buildRolesTestWriterOnly {
		return errors.New("open build has unknown roles")
	}
	if saved.Roles == buildRolesTestWriterOnly && !saved.TestWriterOnly {
		return errors.New("test_writer_only role is valid only on a Studio test-writer-only build")
	}
	if err := validateStudioOpenBuild(saved); err != nil {
		return err
	}
	if _, _, err := designeval.StoryScenarios(saved.Stories); err != nil {
		return fmt.Errorf("open build stories: %w", err)
	}
	tw := saved.TestWriter
	if (tw.State == testsAssigned || saved.Roles == buildRolesBuilderOnly) && len(tw.CoverageStatements) > 0 {
		return errors.New("unreported or builder-only build must not carry writer coverage statements")
	}
	noVerdictFields := tw.Reason == "" && tw.Step == "" && tw.Repair == ""
	var valid, verdict bool
	switch tw.State {
	case testsAssigned, testsReported:
		valid = len(tw.Findings) == 0 && tw.Commit == "" && noVerdictFields
	case testsNeedChanges:
		valid, verdict = len(tw.Findings) > 0 && tw.Commit == "" && noVerdictFields, true
	case testsAccepted:
		valid, verdict = len(tw.Findings) == 0 && commitIDPattern.MatchString(tw.Commit) && noVerdictFields, true
	case testsCouldNotRun:
		valid = len(tw.Findings) == 0 && tw.Commit == "" && boundedText(tw.Reason, maxCheckReason)
		if saved.ReportNumber == 0 {
			// A preparation failure: this version saves its typed repair and
			// no step; one saved before v0.5.0 has a step and no repair,
			// which later saves carry forward. It stays accepted while any
			// project state Highbay supports can hold one
			// (testerCheckReading.preparationNext).
			valid = valid && (tw.Step == "" && validPreparationRepair(tw.Repair) ||
				boundedText(tw.Step, maxCheckStep) && tw.Repair == "")
		} else {
			valid = valid && boundedText(tw.Step, maxCheckStep) && tw.Repair == ""
		}
		verdict = true
	case testsAwaitingCheckCleanup, testsReadyToResubmit:
		valid = len(tw.Findings) == 0 && tw.Commit == "" && tw.Step == "" && tw.Repair == "" &&
			boundedText(tw.Reason, maxCheckReason) && saved.ReportNumber > 0
		verdict = true
	default:
		return errors.New("open build has an unknown test-writer state")
	}
	if !valid || verdict == tw.CheckedAt.IsZero() || tw.Attempt < 0 {
		return errors.New("open build test-writer fields or verdict time do not match its state")
	}
	if tw.State == testsAssigned && saved.ReportNumber != 0 ||
		tw.State == testsReported && saved.ReportNumber == 0 {
		return errors.New("open build report number does not match its test-writer state")
	}
	return nil
}

// verdictState keeps a stopped check visible while the owner frees the
// working copy and after the Tester can resubmit. Finished builds keep that
// verdict without carrying forward a resubmission.
func (tw testWriterAssignment) verdictState() string {
	switch tw.State {
	case testsAwaitingCheckCleanup, testsReadyToResubmit:
		return testsCouldNotRun
	default:
		return tw.State
	}
}

// validateStudioOpenBuild checks Studio slice and base_generation invariants.
func validateStudioOpenBuild(saved buildFile) error {
	if saved.Answers == nil || saved.Examples == nil || saved.PreservedBehaviors == nil {
		return errors.New("studio build requires non-nil agreed answers, examples, and preserved_behaviors")
	}
	if saved.AttemptID == "" || saved.BaseGeneration < 0 {
		return errors.New("studio build requires attempt_id and non-negative base_generation")
	}
	if len(saved.Targets) == 0 && len(saved.PendingTargets) > 0 && saved.TargetSetup.State != "ready" {
		if len(saved.BaseCommits) != 0 || saved.AssembledCommit != "" || saved.PendingBaseGen != nil ||
			len(saved.Slices) != 0 || len(saved.WorkerSlots) != 0 || saved.TestWriterOnly {
			return errors.New("preparing initial studio build must not carry published commits or slices")
		}
		return nil
	}
	if !commitIDPattern.MatchString(saved.BaseCommits[0]) || !commitIDPattern.MatchString(saved.BaseCommits[saved.BaseGeneration]) {
		return errors.New("studio build requires valid base_commits for g0 and active base_generation")
	}
	if saved.AssembledCommit != "" && !commitIDPattern.MatchString(saved.AssembledCommit) {
		return errors.New("studio build has invalid assembled_commit")
	}
	if saved.AutoVerifyFailure != nil {
		if !commitIDPattern.MatchString(saved.AutoVerifyFailure.AssembledCommit) ||
			!boundedText(saved.AutoVerifyFailure.Reason, maxCheckReason) ||
			saved.AutoVerifyFailure.FailedAt.IsZero() {
			return errors.New("studio build has invalid auto_verify_failure")
		}
	}
	if saved.PendingBaseGen != nil && saved.PendingBaseGen.Generation != saved.BaseGeneration+1 {
		return errors.New("studio build pending_base_gen must equal base_generation + 1")
	}
	if saved.TestWriterOnly {
		if len(saved.Slices) > 0 || saved.AssembledCommit == "" {
			return errors.New("studio test_writer_only build must have zero slices and assembled_commit at g0")
		}
		return nil
	}
	if len(saved.Slices) == 0 || len(saved.WorkerSlots) == 0 {
		return errors.New("studio slice build requires slices and worker_slots")
	}
	seenServices := make(map[string]bool, len(saved.Slices))
	for _, sl := range saved.Slices {
		if sl.ServiceKey == "" || seenServices[sl.ServiceKey] {
			return errors.New("studio slice build requires unique non-empty service_key entries")
		}
		seenServices[sl.ServiceKey] = true
		if sl.FindingCount < 0 || (sl.FindingCount > 0) != (len(sl.Findings) > 0) {
			return errors.New("studio slice carry findings require a positive count and a message")
		}
		if failure := sl.LatestCheckFailure; failure != nil &&
			(sl.State != "needs_changes" || failure.Count < 1 || failure.Message == "" ||
				len(failure.Message) > maxSliceFailureMessageBytes) {
			return errors.New("a failed slice check requires a needs_changes slice, a positive count, and a bounded message")
		}
		if source := sl.SourceBranch; source != nil && (sl.State != "checked" ||
			!commitIDPattern.MatchString(source.Commit) || len(source.Commit) != len(sl.SliceCommit) ||
			source.Commit == sl.SliceCommit || source.BaseGeneration < 0 ||
			source.BaseGeneration >= sl.BaseGeneration ||
			!commitIDPattern.MatchString(saved.BaseCommits[source.BaseGeneration])) {
			return errors.New("a checked slice source_branch requires a distinct editing commit and an earlier saved base")
		}
		switch sl.State {
		case "queued":
			if sl.SliceCommit != "" || sl.TreeDigest != "" || sl.ProofDigest != "" {
				return errors.New("queued slice must not carry checked commit digests")
			}
		case "active":
			if sl.WorkerSlot < 0 || sl.SliceCommit != "" || sl.openFindingCount() != 0 {
				return errors.New("active slice requires assigned worker_slot, empty checked commit, and zero findings")
			}
		case "needs_changes":
			if sl.WorkerSlot < 0 || sl.SliceCommit != "" || sl.openFindingCount() < 1 {
				return errors.New("needs_changes slice requires assigned worker_slot, empty checked commit, and nonempty findings")
			}
		case "checked":
			if !commitIDPattern.MatchString(sl.SliceCommit) || !commitIDPattern.MatchString(sl.TreeDigest) ||
				sl.ProofDigest == "" || sl.openFindingCount() != 0 {
				return errors.New("checked slice requires valid slice_commit, tree_digest, proof_digest, and zero findings")
			}
		default:
			return fmt.Errorf("studio slice %q has unknown state %q", sl.ServiceKey, sl.State)
		}
	}
	return nil
}

// loadOpenBuild reads the current numbered build from the project build record.
func (s *cardStore) loadOpenBuild() (buildFile, bool, error) {
	state, err := s.loadProjectBuilds()
	if err != nil || state.Current == nil {
		return buildFile{}, false, err
	}
	return *state.Current, true, nil
}

// loadProjectBuilds reads the project's build record without following paths
// supplied by an external editor or another process.
func (s *cardStore) loadProjectBuilds() (projectBuilds, error) {
	if s.lock == nil {
		return projectBuilds{}, errCardsClosed
	}
	state, err := readProjectBuildsFile(s.dir)
	if err != nil {
		return projectBuilds{}, err
	}
	if state.Current != nil {
		state.Current.startup = state.Startup
		state.Current.deriveTesterCleanupAssignment(state.TesterCheck)
	}
	return state, nil
}

// readProjectBuildsFile reads, decodes, and validates build.json inside
// cardsDir without creating directories, acquiring locks, or mutating disk
// state. A missing record returns an empty projectBuilds and nil error.
func readProjectBuildsFile(cardsDir string) (projectBuilds, error) {
	f, err := os.OpenFile(filepath.Join(cardsDir, openBuildRecordFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return projectBuilds{}, nil
	}
	if err != nil {
		return projectBuilds{}, fmt.Errorf("read project builds: %w", err)
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return projectBuilds{}, errors.Join(errors.New("record is not a regular file"), statErr, f.Close())
	}
	data, readErr := io.ReadAll(f)
	if err := errors.Join(readErr, f.Close()); err != nil {
		return projectBuilds{}, fmt.Errorf("read project builds: %w", err)
	}
	var state projectBuilds
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&state); err != nil {
		return projectBuilds{}, fmt.Errorf("decode project builds: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return projectBuilds{}, errors.New("decode project builds: trailing data")
	}
	if err := validateProjectBuilds(state); err != nil {
		return projectBuilds{}, err
	}
	return state, nil
}

// setAsideUnreadableBuildFile renames the project build record next to
// itself (build.json.unreadable-<UTC time>) after a failed load, keeping the
// bytes for inspection, so the next build starts empty instead of the
// project being unable to start any build again. Only a build start calls
// it: reads never rename, and saving progress over an unreadable history
// still refuses in loadProjectBuilds. A missing record is not an error.
func (s *cardStore) setAsideUnreadableBuildFile() error {
	if s.lock == nil {
		return errCardsClosed
	}
	name := openBuildRecordFile + ".unreadable-" + time.Now().UTC().Format("20060102T150405.999999999Z")
	err := os.Rename(filepath.Join(s.dir, openBuildRecordFile), filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("set aside unreadable project builds: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("set aside unreadable project builds: %w", err)
	}
	return nil
}

// saveOpenBuild saves worker progress while preserving the other project build
// state. Callers hold the card lock throughout the operation.
func (s *cardStore) saveOpenBuild(saved buildFile) error {
	state, err := s.loadProjectBuilds()
	if err != nil {
		return err
	}
	state.Current = &saved
	return s.saveProjectBuilds(state)
}

// validateProjectBuilds rejects an ambiguous agreement or build record before
// the project uses it to offer work.
func validateProjectBuilds(state projectBuilds) error {
	if err := validateCopyUpdates(state.CopyUpdates); err != nil {
		return err
	}
	if err := state.TesterCheck.validate(); err != nil {
		return err
	}
	if err := state.Startup.validate(); err != nil {
		return fmt.Errorf("read project service startup: %w", err)
	}
	if err := validateBuildAgreements(state.SetAside); err != nil {
		return err
	}
	last := 0
	ids := map[string]struct{}{}
	for _, build := range state.Finished {
		if build.Number <= last || build.ChangeID == "" || build.StartedAt.IsZero() || len(build.Targets) == 0 {
			return errors.New("the project has an invalid finished build")
		}
		if build.Merge != nil {
			if build.Merge.RunID == "" || build.mergedTarget() == nil ||
				(build.Merge.Landing != nil && (build.Merge.Landing.Branch == "" || !commitIDPattern.MatchString(build.Merge.Landing.HeadCommit))) {
				return errors.New("the finished build has an invalid merged result")
			}
		}
		switch build.TestWriterState {
		case "", testsAssigned, testsReported, testsNeedChanges, testsAccepted, testsCouldNotRun:
		default:
			return errors.New("the finished build has an unknown test writer state")
		}
		if build.TestWriterReport < 0 {
			return errors.New("the finished build has a negative test writer report")
		}
		last = build.Number
		for _, target := range build.Targets {
			if err := validateBuildTargetInputs(target, ids); err != nil {
				return err
			}
		}
	}
	if state.Current == nil {
		return nil
	}
	if state.Current.Number <= last {
		return errors.New("the current build does not follow its finished builds")
	}
	if err := validateOpenBuild(*state.Current); err != nil {
		return err
	}
	if offer := state.Current.TargetSetup.CopyOffer; offer.ID != "" &&
		(state.copyUpdate(offer.Slot) != nil || state.copyUpdateByID(offer.ID) != nil) {
		return errors.New("the stopped build offers a review already held by the project")
	}
	if id := state.Current.TargetSetup.CopyHoldID; id != "" &&
		!slices.ContainsFunc(state.CopyUpdates, func(hold workingCopyUpdate) bool {
			return hold.ID == id && hold.Setup != (setupCopyRecovery{})
		}) {
		return errors.New("the stopped build names an unavailable working copy hold")
	}
	if state.Current.TestWriter.State == testsAwaitingCheckCleanup &&
		(state.TesterCheck == nil || !state.TesterCheck.Confirmed) {
		return errors.New("the open build is waiting for cleanup without a confirmed Tester check")
	}
	if err := validateStoredCoverageShape(*state.Current); err != nil {
		return err
	}
	if err := state.Current.validateCopyReviews(); err != nil {
		return err
	}
	if attempt := state.Current.MergeAttempt; attempt != nil {
		validTarget := slices.ContainsFunc(state.Current.Targets, func(target publishedBuildTarget) bool {
			return target.ID == attempt.TargetID
		})
		if !validTarget || attempt.RunID == "" || attempt.Branch == "" ||
			!commitIDPattern.MatchString(attempt.BaseCommit) || !commitIDPattern.MatchString(attempt.Tree) {
			return errors.New("the current build has an invalid merge attempt")
		}
	}
	return validateBuildTargets(*state.Current)
}

// finishCurrentBuild records the current build's targets before it is closed.
// The previous writable assignments are no longer used.
func (state *projectBuilds) finishCurrentBuild(merge *buildMerge) {
	current := state.Current
	if len(current.Targets) > 0 {
		build := finishedBuild{
			Number: current.Number, ChangeID: current.ChangeID, StartedAt: current.StartedAt,
			Merge:           merge,
			TestWriterState: current.TestWriter.verdictState(), TestWriterRevision: current.RequestRevision,
			TestWriterReport: current.ReportNumber,
			TestWriterRead:   current.TestWriter.Read, TestWriterOutcomeRead: current.TestWriter.OutcomeRead,
			TestWriterCheckedAt: current.TestWriter.CheckedAt,
			TestWriterCommit:    current.TestWriter.Commit, TestWriterReason: current.TestWriter.Reason,
			TestWriterStep: testerCheckReading{}.next(*current).step,
		}
		if handles := builderHandles(*current); len(handles) > 0 {
			build.Builders = &closedBuilderWork{
				Revision: current.RequestRevision, Handles: handles, Read: current.Builder.TerminalRead,
			}
		}
		for _, target := range current.Targets {
			build.Targets = append(build.Targets, target.buildTarget)
		}
		if current.PendingBaseGen != nil && current.PendingBaseGen.Target != nil {
			build.Targets = append(build.Targets, *current.PendingBaseGen.Target)
		}
		for _, transition := range current.PendingTargets {
			build.Targets = append(build.Targets, transition.buildTarget)
		}
		state.Finished = append(state.Finished, build)
	}
	state.retiredMergeReview = mergeReviewBuildKey(current.Number, current.StartedAt)
	state.Current = nil
}

// mergedTarget selects the target identified by the saved merge, which may
// precede targets accepted for the same numbered build.
func (build finishedBuild) mergedTarget() *buildTarget {
	if build.Merge == nil {
		return nil
	}
	for _, target := range build.Targets {
		if target.ID == build.Merge.TargetID {
			return &target
		}
	}
	return nil
}

// saveProjectBuilds saves project-owned facts even if their original caller
// has left. Callers hold the card lock.
func (s *cardStore) saveProjectBuilds(state projectBuilds) error {
	return s.commitProjectBuilds(context.Background(), state)
}

// commitProjectBuilds stages a complete record and atomically publishes it
// while ctx is live. On a directory-sync error the new record is visible,
// but its survival across a crash is uncertain (unflushedSaveError). Once the
// record is durable, it removes the private merge comparison of a build the
// record closed; a failed removal returns leftoverFilesError, and the next
// server start removes it (recoverClosedMergeReviews). Callers hold the card
// lock.
func (s *cardStore) commitProjectBuilds(ctx context.Context, state projectBuilds) error {
	if s.lock == nil {
		return errCardsClosed
	}
	if err := validateProjectBuilds(state); err != nil {
		return err
	}
	if state.Current != nil {
		saved := *state.Current
		saved.StartedAt = saved.StartedAt.UTC()
		saved.TestWriter.CheckedAt = saved.TestWriter.CheckedAt.UTC()
		saved.MadeFrom.Start = utcMadeFromStart(saved.MadeFrom.Start)
		saved.CopyReviews = slices.DeleteFunc(slices.Clone(saved.CopyReviews), func(review builderCopyReview) bool {
			_, current := saved.copyReviewByID(string(review.Evidence.ID))
			return !current
		})
		saved.TesterCopyReview = saved.testerCopyReview()
		state.Current = &saved
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode project builds: %w", err)
	}
	staging := filepath.Join(s.dir, openBuildStagingFile)
	f, err := openRegularStaging(unix.AT_FDCWD, staging)
	if err == nil {
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return errors.Join(cancelErr, os.Remove(staging))
		}
		err = os.Rename(staging, filepath.Join(s.dir, openBuildRecordFile))
	}
	if err != nil {
		return fmt.Errorf("save project builds: %w", err)
	}
	syncErr := s.syncBuildRecord()
	notifyAssignmentsChanged(s.assignmentsChanged)
	s.buildsSaved(state)
	if syncErr != nil {
		return &unflushedSaveError{err: fmt.Errorf("sync project builds: %w", syncErr)}
	}
	if state.retiredMergeReview != "" {
		dir := filepath.Join(s.dir, mergeReviewDirectory, state.retiredMergeReview)
		if err := os.RemoveAll(dir); err != nil {
			return &leftoverFilesError{err: fmt.Errorf("remove the closed build's private merge comparison: %w", err)}
		}
	}
	return nil
}

// syncBuildRecord makes the published build record's directory entry durable.
func (s *cardStore) syncBuildRecord() error {
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	return errors.Join(s.syncBuildDir(dir), dir.Close())
}

// notifyAssignmentsChanged asks the team to reread available work after a write.
// One pending read covers any number of writes.
func notifyAssignmentsChanged(changed chan<- struct{}) {
	select {
	case changed <- struct{}{}:
	default:
	}
}

// testsBaseCommit returns the immutable base that pins the Tester's design
// and generated contracts for the published target.
func (b buildFile) testsBaseCommit() string {
	if count := len(b.Targets); count > 0 {
		return b.Targets[count-1].BaseCommit
	}
	if c := b.BaseCommits[0]; c != "" {
		return c
	}
	return b.Base
}

// testerTarget returns the published target the Tester's work answers to.
func (b buildFile) testerTarget() testerTarget {
	target := testerTarget{base: b.testsBaseCommit()}
	if count := len(b.Targets); count > 0 {
		target.id = b.Targets[count-1].ID
	}
	return target
}

// existingSuiteCommit returns the committed suite selected for the current
// published target, if that target needed no new written tests.
func (b buildFile) existingSuiteCommit() string {
	if count := len(b.Targets); count > 0 && b.Targets[count-1].UsesExistingSuite {
		return b.Targets[count-1].BaseCommit
	}
	return ""
}

// writtenSuiteCommit returns the exact project test suite chosen for the
// published target. An empty commit means the Tester still owes a report.
func (b buildFile) writtenSuiteCommit() string {
	if commit := b.existingSuiteCommit(); commit != "" {
		return commit
	}
	if b.TestWriter.State == testsAccepted {
		return b.TestWriter.Commit
	}
	return ""
}
