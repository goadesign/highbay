// This file decides which evaluation belongs to which revision of a saved
// Change Card and what each part of it holds. The records package keeps the
// files.
package controlplane

import (
	"errors"
	"fmt"
	"reflect"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/designeval"
)

// evaluationReference identifies the files that form one complete evaluation.
type evaluationReference struct {
	// Detail identifies the declarations, architecture and contracts for the selected revision.
	Detail records.EvidenceReference `json:"detail"`
	// Workflow identifies the evaluated facts work reads use before opening detail.
	Workflow records.EvidenceReference `json:"workflow"`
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

// hasEvaluation reports whether a revision has an evaluated design, even
// when a workflow reader opened only its saved reference.
func (b evaluationBinding) hasEvaluation(eval *designeval.SystemEvaluation) bool {
	return eval != nil || b.ref != nil
}

// saveEvaluation writes and syncs a complete evaluation before any card can
// refer to it. Historical revisions and baselines can share identical evidence.
func (s *cardStore) saveEvaluation(eval *designeval.SystemEvaluation) (evaluationReference, error) {
	workflow, err := s.files.SaveEvidence(agreementWorkflowOf(eval))
	if err != nil {
		return evaluationReference{}, fmt.Errorf("save evaluation workflow: %w", err)
	}
	detail := *eval
	detail.Outcome, detail.Flows, detail.Decisions, detail.Diagnostics = "", nil, nil, nil
	detail.NewServiceCode, detail.ServiceLocations = nil, nil
	detail.Structural = designeval.StructuralSnapshot{}
	body, err := s.files.SaveEvidence(&detail)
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

// readEvaluation checks the exact referenced body before returning it to a
// design reader. Missing or changed evidence is an error on that revision.
func (s *cardStore) readEvaluation(
	ref evaluationReference, workflow *evaluationWorkflow,
) (*designeval.SystemEvaluation, error) {
	eval, err := records.ReadEvidence[designeval.SystemEvaluation](s.files, ref.Detail)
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
	if isCompleteStudioDraft(eval) != ref.Reviewable || (len(eval.ServiceContracts) > 0) != ref.HasServiceContracts {
		return nil, errors.New("saved design evaluation does not match its workflow reference")
	}
	return eval, nil
}

// readWorkflow opens the exact saved Agreement facts independently of design detail.
func (s *cardStore) readWorkflow(ref records.EvidenceReference) (*evaluationWorkflow, error) {
	workflow, err := records.ReadEvidence[evaluationWorkflow](s.files, ref)
	if err == nil && (workflow.Services == nil || workflow.Structural == nil) {
		return nil, errors.New("saved evaluation workflow lacks its service inputs or structural baseline")
	}
	return workflow, err
}

// checkCurrentEvidence checks the current and waiting references without
// reading their bodies. Selected design reads verify the contents as well.
func (s *cardStore) checkCurrentEvidence(record storedChangeCard) error {
	evaluations := []*evaluationReference{record.evaluation.ref, record.baselineEvaluation.ref}
	if record.proposed != nil {
		evaluations = append(evaluations, record.proposed.evaluation.ref, record.proposed.baselineEvaluation.ref)
	}
	var refs []records.EvidenceReference
	for _, evaluation := range evaluations {
		if evaluation != nil {
			refs = append(refs, evaluation.Detail, evaluation.Workflow)
		}
	}
	return s.files.CheckEvidence(refs...)
}

// referenceFor follows an immutable value when its revision is revised,
// archived, or confirmed. A new evaluation gets a new reference.
func (b evaluationBinding) referenceFor(eval *designeval.SystemEvaluation) *evaluationReference {
	if b.loaded == eval {
		return b.ref
	}
	return nil
}

// validateEvaluationReferences checks the names of a revision's own evaluation
// and of its baseline's. Either is nil when the revision has none.
func validateEvaluationReferences(refs ...*evaluationReference) error {
	for _, ref := range refs {
		if ref != nil && (!ref.Detail.Valid() || !ref.Workflow.Valid()) {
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

// persistCardEvaluations saves each new evaluation and names it in the card
// before the file is encoded. It leaves the caller's historical records intact.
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
