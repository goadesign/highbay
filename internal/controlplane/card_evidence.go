// This file stores the immutable evaluations referenced by saved Change Cards.
package controlplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"golang.org/x/sys/unix"
)

// evidenceReference identifies one immutable file by its exact encoded bytes.
type evidenceReference struct {
	// Digest identifies the exact encoded bytes.
	Digest string `json:"digest"`
	// Size lets work scans verify the referenced file's length without decoding it.
	Size int64 `json:"size"`
}

// evaluationReference identifies the files that form one complete evaluation.
type evaluationReference struct {
	// Detail identifies the declarations, architecture and contracts for the selected revision.
	Detail evidenceReference `json:"detail"`
	// Workflow identifies the evaluated facts work reads use before opening detail.
	Workflow evidenceReference `json:"workflow"`
	// Reviewable is the workflow eligibility established by the evaluation that was saved.
	Reviewable bool `json:"reviewable"`
	// HasServiceContracts distinguishes a Studio build from a Story-only change.
	HasServiceContracts bool `json:"has_service_contracts"`
}

// evaluationWorkflow owns the outcome, diagnostics and Story Decisions that
// work reads need without the design's compiled service and tool contracts.
type evaluationWorkflow struct {
	Outcome     string                               `json:"outcome"`
	Flows       []*genhighbay.StudioFlow             `json:"flows,omitempty"`
	Decisions   []*genhighbay.StudioDecision         `json:"decisions,omitempty"`
	Diagnostics []*genhighbay.StudioDesignDiagnostic `json:"diagnostics,omitempty"`
	// Structural supplies the exact baseline for verifying a chosen Decision option.
	Structural *designeval.StructuralSnapshot `json:"structural"`
	// Services records the inputs compared across revisions to establish affected services.
	Services *designeval.ServiceInputs `json:"services"`
	// ServiceFlows describes how each service participates in Story Flows.
	ServiceFlows map[string]serviceFlowInputs `json:"service_flows,omitempty"`
}

// evaluationBinding tracks the saved identity of the immutable value a caller loaded.
type evaluationBinding struct {
	ref    *evaluationReference
	loaded *designeval.SystemEvaluation
	// workflow is the selected Story shared by the Agreement check and its view.
	workflow *evaluationWorkflow
}

// reviewable uses the same predicate at publication and in workflow reads.
func (b evaluationBinding) reviewable(eval *designeval.SystemEvaluation) bool {
	if b.ref != nil && b.loaded == eval {
		return b.ref.Reviewable
	}
	return isCompleteStudioDraft(eval)
}

// hasServiceContracts follows the selected evaluation's saved build inputs.
func (b evaluationBinding) hasServiceContracts(eval *designeval.SystemEvaluation) bool {
	if b.ref != nil && b.loaded == eval {
		return b.ref.HasServiceContracts
	}
	return eval != nil && len(eval.ServiceContracts) > 0
}

// cardEvidenceDirectory is private to the same store as the referring card.
const cardEvidenceDirectory = "evaluations"

// hasEvaluation reports whether a revision has an evaluated design, even
// when a workflow reader opened only its saved reference.
func (b evaluationBinding) hasEvaluation(eval *designeval.SystemEvaluation) bool {
	return eval != nil || b.ref != nil
}

// saveEvaluation writes and syncs a complete evaluation before any card can
// refer to it. Historical revisions and baselines can share identical evidence.
func (s *cardStore) saveEvaluation(eval *designeval.SystemEvaluation) (evaluationReference, error) {
	if s.lock == nil {
		return evaluationReference{}, errCardsClosed
	}
	workflow, err := s.saveEvidence(agreementWorkflowOf(eval))
	if err != nil {
		return evaluationReference{}, fmt.Errorf("save evaluation workflow: %w", err)
	}
	detail := *eval
	detail.Outcome, detail.Flows, detail.Decisions, detail.Diagnostics = "", nil, nil, nil
	detail.NewServiceCode, detail.ServiceLocations = nil, nil
	detail.Structural = designeval.StructuralSnapshot{}
	body, err := s.saveEvidence(&detail)
	if err != nil {
		return evaluationReference{}, fmt.Errorf("save evaluation detail: %w", err)
	}
	return evaluationReference{
		Detail: body, Workflow: workflow, Reviewable: isCompleteStudioDraft(eval),
		HasServiceContracts: len(eval.ServiceContracts) > 0,
	}, nil
}

// agreementWorkflowOf selects the evaluated facts for the Agreement gate.
func agreementWorkflowOf(eval *designeval.SystemEvaluation) *evaluationWorkflow {
	workflow := flowWorkflowOf(eval)
	if workflow != nil {
		workflow.Services = designeval.ServiceInputsOf(eval)
	}
	return workflow
}

// workflowOf selects the exact evaluated Story and evaluation status.
func workflowOf(eval *designeval.SystemEvaluation) *evaluationWorkflow {
	if eval == nil {
		return nil
	}
	return &evaluationWorkflow{
		Outcome: eval.Outcome, Flows: eval.Flows, Decisions: eval.Decisions, Diagnostics: eval.Diagnostics,
		Structural: &eval.Structural,
	}
}

// revisionWorkflow opens only the selected revision's evaluated Story and
// diagnostics. A draft whose evaluation has not run has no workflow evidence.
func (record storedChangeCard) revisionWorkflow(revision storedRevision) (*evaluationWorkflow, error) {
	return record.store.agreementWorkflow(revision.systemEval, revision.evaluation)
}

// agreementWorkflow reads the saved facts, or derives them from an evaluation
// that is still being prepared and has no saved reference.
func (s *cardStore) agreementWorkflow(eval *designeval.SystemEvaluation, binding evaluationBinding) (*evaluationWorkflow, error) {
	ref := binding.referenceFor(eval)
	if ref == nil {
		return agreementWorkflowOf(eval), nil
	}
	if binding.workflow != nil {
		return binding.workflow, nil
	}
	if s == nil {
		return nil, errors.New("the saved revision has no evidence store")
	}
	return s.readWorkflow(ref.Workflow)
}

// saveEvidence makes an immutable part durable before returning its reference.
func (s *cardStore) saveEvidence(value any) (_ evidenceReference, retErr error) {
	data, err := json.Marshal(value)
	if err != nil {
		return evidenceReference{}, fmt.Errorf("encode saved design evidence: %w", err)
	}
	sum := sha256.Sum256(data)
	ref := evidenceReference{Digest: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	dir := filepath.Join(s.dir, cardEvidenceDirectory)
	switch err := os.Mkdir(dir, 0o700); {
	case err == nil:
		if err := syncDir(s.dir); err != nil {
			return evidenceReference{}, fmt.Errorf("sync design evaluation directory: %w", err)
		}
	case errors.Is(err, os.ErrExist):
	default:
		return evidenceReference{}, fmt.Errorf("create design evaluation directory: %w", err)
	}

	fd, err := s.openEvidenceDirectory()
	if err != nil {
		return evidenceReference{}, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()

	// Verify an existing object before using it as the published identity of
	// a new evaluation. Card updates that already hold a reference do not
	// re-encode its body.
	body, err := openEvaluationFile(fd, ref)
	switch {
	case err == nil:
		hash := sha256.New()
		_, readErr := io.Copy(hash, body)
		if err := errors.Join(readErr, body.Close()); err != nil {
			return evidenceReference{}, fmt.Errorf("read saved design evaluation: %w", err)
		}
		if !bytes.Equal(hash.Sum(nil), sum[:]) {
			return evidenceReference{}, errors.New("saved design evidence does not match its reference")
		}
		if err := fsyncDir(fd); err != nil {
			return evidenceReference{}, fmt.Errorf("sync saved design evaluation: %w", err)
		}
	case errors.Is(err, os.ErrNotExist):
		if _, err := writeAtomic(fd, ref.Digest+".json", data, true); err != nil {
			return evidenceReference{}, fmt.Errorf("save design evidence: %w", err)
		}
	default:
		return evidenceReference{}, err
	}
	return ref, nil
}

// readEvaluation checks the exact referenced body before returning it to a
// design reader. Missing or changed evidence is an error on that revision.
func (s *cardStore) readEvaluation(
	ref evaluationReference, workflow *evaluationWorkflow,
) (*designeval.SystemEvaluation, error) {
	eval, err := readEvidence[designeval.SystemEvaluation](s, ref.Detail)
	if err != nil {
		return nil, fmt.Errorf("read evaluation detail: %w", err)
	}
	if eval.Outcome != "" || len(eval.Flows) != 0 || len(eval.Decisions) != 0 || len(eval.Diagnostics) != 0 ||
		len(eval.NewServiceCode) != 0 || len(eval.ServiceLocations) != 0 ||
		!reflect.DeepEqual(eval.Structural, designeval.StructuralSnapshot{}) {
		return nil, errors.New("the evaluation detail contains workflow facts")
	}
	eval.Outcome, eval.Flows, eval.Decisions, eval.Diagnostics = workflow.Outcome, workflow.Flows, workflow.Decisions, workflow.Diagnostics
	eval.NewServiceCode, eval.ServiceLocations = workflow.Services.NewServiceCode, workflow.Services.Locations
	eval.AdoptedPrograms = workflow.Services.AdoptedPrograms
	eval.Structural = *workflow.Structural
	if !hasSavedActionEvidence(eval) {
		return nil, genhighbay.MakeConflict(errors.New(
			"This saved design lacks the action evidence required by this version of Highbay. " +
				"Open it with the Highbay version that saved it, or start a new request.",
		))
	}
	if isCompleteStudioDraft(eval) != ref.Reviewable || (len(eval.ServiceContracts) > 0) != ref.HasServiceContracts {
		return nil, errors.New("saved design evaluation does not match its workflow reference")
	}
	return eval, nil
}

// hasSavedActionEvidence checks the selected evaluation's required fields
// before it is sent to design readers. An empty step action list is valid.
func hasSavedActionEvidence(eval *designeval.SystemEvaluation) bool {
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

// readWorkflow opens the exact saved Agreement facts independently of design detail.
func (s *cardStore) readWorkflow(ref evidenceReference) (*evaluationWorkflow, error) {
	workflow, err := readEvidence[evaluationWorkflow](s, ref)
	if err == nil && (workflow.Services == nil || workflow.Structural == nil) {
		return nil, errors.New("saved evaluation workflow lacks its service inputs or structural baseline")
	}
	return workflow, err
}

// readEvidence verifies an immutable file before returning the decoded value.
func readEvidence[T any](s *cardStore, ref evidenceReference) (_ *T, retErr error) {
	fd, err := s.openEvidenceDirectory()
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	body, err := openEvaluationFile(fd, ref)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, body.Close()) }()

	var value *T
	hash := sha256.New()
	decoder := json.NewDecoder(io.TeeReader(body, hash))
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode saved design evaluation: %w", err)
	}
	if err := decoder.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil, errors.New("saved design evaluation contains trailing data")
	}
	if value == nil || hex.EncodeToString(hash.Sum(nil)) != ref.Digest {
		return nil, errors.New("saved design evidence does not match its reference")
	}
	return value, nil
}

// openEvidenceDirectory uses the same private storage and regular-file
// restrictions as the Change Card store. The caller closes the descriptor.
func (s *cardStore) openEvidenceDirectory() (int, error) {
	fd, err := unix.Open(
		filepath.Join(s.dir, cardEvidenceDirectory), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0,
	)
	if err != nil {
		return -1, fmt.Errorf("open design evaluation directory: %w", err)
	}
	var info unix.Stat_t
	err = unix.Fstat(fd, &info)
	if err == nil && (info.Uid != uint32(os.Geteuid()) || info.Mode&0o777 != 0o700) {
		err = errors.New("design evaluation directory must be private to this account")
	}
	if err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

// checkCurrentEvidence checks the current and waiting references without
// reading their bodies. Selected design reads verify the contents as well.
func (s *cardStore) checkCurrentEvidence(record storedChangeCard) (retErr error) {
	evaluations := []*evaluationReference{record.evaluation.ref, record.baselineEvaluation.ref}
	if record.proposed != nil {
		evaluations = append(evaluations, record.proposed.evaluation.ref, record.proposed.baselineEvaluation.ref)
	}
	var refs []evidenceReference
	for _, evaluation := range evaluations {
		if evaluation != nil {
			refs = append(refs, evaluation.Detail, evaluation.Workflow)
		}
	}
	dirFD := -1
	defer func() {
		if dirFD >= 0 {
			retErr = errors.Join(retErr, unix.Close(dirFD))
		}
	}()
	for i, ref := range refs {
		if slices.Contains(refs[:i], ref) {
			continue
		}
		if dirFD < 0 {
			var err error
			dirFD, err = s.openEvidenceDirectory()
			if err != nil {
				return err
			}
		}
		file, err := openEvaluationFile(dirFD, ref)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	return nil
}

// openEvaluationFile checks identity syntax, file type and exact length
// before any body read. The check also supports assignment reads.
func openEvaluationFile(dirFD int, ref evidenceReference) (*os.File, error) {
	if !ref.valid() {
		return nil, errors.New("invalid saved design evaluation reference")
	}
	name := ref.Digest + ".json"
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open saved design evaluation: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	info, err := f.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() != ref.Size) {
		err = errors.New("saved design evaluation length or file type does not match its reference")
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// valid checks the exact file identity accepted by the store.
func (ref evidenceReference) valid() bool {
	return ref.Size > 0 && cardFileDigestPattern.MatchString(ref.Digest)
}

// referenceFor follows an immutable value when its revision is revised,
// archived, or confirmed. A new evaluation gets a new reference.
func (b evaluationBinding) referenceFor(eval *designeval.SystemEvaluation) *evaluationReference {
	if b.loaded == eval {
		return b.ref
	}
	return nil
}

// validateEvaluationFields accepts the current references and the previous
// format's inline evaluations. Each slot may use only one representation.
func validateEvaluationFields(
	eval *designeval.SystemEvaluation, ref *evaluationReference,
	baseline *designeval.SystemEvaluation, baselineRef *evaluationReference,
) error {
	for _, entry := range []struct {
		value *designeval.SystemEvaluation
		ref   *evaluationReference
	}{
		{value: eval, ref: ref},
		{value: baseline, ref: baselineRef},
	} {
		if entry.ref == nil {
			continue
		}
		if entry.value != nil {
			return errors.New("a saved design evaluation has both an inline body and a reference")
		}
		if !entry.ref.Detail.valid() || !entry.ref.Workflow.valid() {
			return errors.New("invalid saved design evaluation reference")
		}
	}
	return nil
}

// decodeStoredCard binds any selected revision read to the same store that
// validated the card's identity.
func (s *cardStore) decodeStoredCard(label, name string, exactID bool, data []byte) (storedChangeCard, error) {
	record, err := decodeCardBytes(label, name, exactID, data)
	if err != nil {
		return storedChangeCard{}, err
	}
	record.store = s
	return record, nil
}

// readCurrentEvaluations opens the revision in force and, when present, its
// waiting proposal. Historical bodies stay on disk until selected.
func (s *cardStore) readCurrentEvaluations(record *storedChangeCard) error {
	if err := s.readBoundEvaluation(&record.systemEval, &record.evaluation); err != nil {
		return err
	}
	if err := readArchitecture(&record.architecture, &record.architectureDigest, record.systemEval); err != nil {
		return err
	}
	if err := s.readBoundEvaluation(&record.baselineEval, &record.baselineEvaluation); err != nil {
		return err
	}
	proposal := record.proposed
	if proposal == nil {
		return nil
	}
	if sameEvaluation(proposal.baselineEvaluation.ref, record.baselineEvaluation.ref) {
		proposal.baselineEvaluation = record.baselineEvaluation
		proposal.baselineEval = record.baselineEval
	}
	return s.readRevisionEvaluations(proposal)
}

// readRevisionEvaluations materializes only the evidence owned by the chosen
// revision, including its exact baseline.
func (s *cardStore) readRevisionEvaluations(revision *storedRevision) error {
	if err := s.readRevisionDetail(revision); err != nil {
		return err
	}
	return s.readBoundEvaluation(&revision.baselineEval, &revision.baselineEvaluation)
}

// readRevisionDetail opens the selected design and its architecture preview.
func (s *cardStore) readRevisionDetail(revision *storedRevision) error {
	if err := s.readBoundEvaluation(&revision.systemEval, &revision.evaluation); err != nil {
		return err
	}
	return readArchitecture(&revision.architecture, &revision.architectureDigest, revision.systemEval)
}

// readArchitecture resolves a preview from the exact evaluation it refers to.
func readArchitecture(architecture **savedArchitecture, digest *string, eval *designeval.SystemEvaluation) error {
	if *digest == "" {
		return nil
	}
	if eval == nil {
		return errors.New("the saved architecture has no design evaluation")
	}
	saved := architectureFromEvaluation(*digest, eval)
	if err := validateArchitecture(saved); err != nil {
		return err
	}
	*architecture, *digest = saved, ""
	return nil
}

// readBoundEvaluation remembers the reference of the value it opened without
// adding a cache or changing any persisted workflow state.
func (s *cardStore) readBoundEvaluation(
	value **designeval.SystemEvaluation, binding *evaluationBinding,
) error {
	if binding.ref == nil || binding.loaded != nil {
		return nil
	}
	if binding.workflow == nil {
		workflow, err := s.readWorkflow(binding.ref.Workflow)
		if err != nil {
			return fmt.Errorf("read evaluation workflow: %w", err)
		}
		binding.workflow = workflow
	}
	eval, err := s.readEvaluation(*binding.ref, binding.workflow)
	if err != nil {
		return err
	}
	*value = eval
	binding.loaded = eval
	return nil
}

// sameEvaluation identifies a shared baseline without reading it twice.
func sameEvaluation(a, b *evaluationReference) bool {
	return a != nil && b != nil && *a == *b
}

// persistCardEvaluations replaces inline bodies with references before the
// card file is encoded. It leaves the caller's historical records intact.
func (s *cardStore) persistCardEvaluations(file *cardFile) error {
	useEvaluatedArchitecture(&file.Architecture, &file.ArchitectureDigest, file.SystemEval)
	if err := s.persistEvaluation(&file.SystemEval, &file.Evaluation); err != nil {
		return err
	}
	if err := s.persistEvaluation(&file.BaselineEval, &file.BaselineEvaluation); err != nil {
		return err
	}
	if file.Proposed != nil {
		if err := s.persistProposedEvaluations(file.Proposed); err != nil {
			return err
		}
	}
	if len(file.DesignHistory) == 0 {
		return nil
	}
	history := make(map[string]savedHistoricalDesign, len(file.DesignHistory))
	for id, item := range file.DesignHistory {
		if item.Revision == nil {
			return errors.New("saved design history lacks its revision")
		}
		revision := *item.Revision
		if err := s.persistProposedEvaluations(&revision); err != nil {
			return err
		}
		item.Revision = &revision
		history[id] = item
	}
	file.DesignHistory = history
	return nil
}

// persistProposedEvaluations publishes the body and baseline of one revision.
func (s *cardStore) persistProposedEvaluations(revision *proposedFile) error {
	useEvaluatedArchitecture(&revision.Architecture, &revision.ArchitectureDigest, revision.SystemEval)
	if err := s.persistEvaluation(&revision.SystemEval, &revision.Evaluation); err != nil {
		return err
	}
	return s.persistEvaluation(&revision.BaselineEval, &revision.BaselineEvaluation)
}

// useEvaluatedArchitecture stores topology once when it exactly matches the
// evaluation. A previous preview with distinct topology stays readable as saved.
func useEvaluatedArchitecture(architecture **savedArchitecture, digest *string, eval *designeval.SystemEvaluation) {
	if *architecture != nil && eval != nil && reflect.DeepEqual(*architecture, architectureFromEvaluation((*architecture).DesignDigest, eval)) {
		*digest = (*architecture).DesignDigest
		*architecture = nil
	}
}

// persistEvaluation writes a new body or retains the exact unchanged reference.
func (s *cardStore) persistEvaluation(value **designeval.SystemEvaluation, ref **evaluationReference) error {
	if *ref != nil {
		*value = nil
		return nil
	}
	if *value == nil {
		return nil
	}
	saved, err := s.saveEvaluation(*value)
	if err != nil {
		return err
	}
	*ref = &saved
	*value = nil
	return nil
}

// convertInlineEvaluations migrates the previous disk format once per valid
// card while holding the store's writer lock. The old card remains readable
// until the new references are durable and its replacement is published.
func (s *cardStore) convertInlineEvaluations() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("read cards directory for evaluation conversion: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isHexCardFilename(name) {
			continue
		}
		input, err := openCardRegularFileNoFollow(filepath.Join(s.dir, name))
		if err != nil {
			// The regular scan reports pre-existing unreadable cards.
			continue
		}
		file, decodeErr := decodeCardReader(name, input)
		if err := errors.Join(decodeErr, input.Close()); err != nil || !file.hasInlineEvaluations() {
			continue
		}
		record, err := cardFromFile(name, name, false, file)
		if err != nil {
			continue
		}
		if err := s.saveCardFile(record.card.ChangeID, file); err != nil {
			return fmt.Errorf("convert previous Change Card format: %w", err)
		}
	}
	return nil
}

// hasInlineEvaluations reports whether a record still embeds previous-format
// evidence. Cards without an evaluation need no rewrite.
func (file cardFile) hasInlineEvaluations() bool {
	if file.SystemEval != nil || file.BaselineEval != nil || hasInlineProposalEvaluations(file.Proposed) {
		return true
	}
	for _, item := range file.DesignHistory {
		if hasInlineProposalEvaluations(item.Revision) {
			return true
		}
	}
	return false
}

// hasInlineProposalEvaluations applies the same check to a waiting or archived revision.
func hasInlineProposalEvaluations(file *proposedFile) bool {
	return file != nil && (file.SystemEval != nil || file.BaselineEval != nil)
}
