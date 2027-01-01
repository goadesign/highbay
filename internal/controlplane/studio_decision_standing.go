// This file determines which saved change owns each Decision in an evaluated design.
package controlplane

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// revisionDecisionAssessment is shared by Agreement, Needs you, the Studio,
// and Story refresh. The evaluated Story remains the authored design.
type revisionDecisionAssessment struct {
	// carried shows Story options that remain for the person to authorize at Agreement.
	carried map[string]*genhighbay.StudioDecisionOption
	// standing records the decision outcome by stable key.
	standing map[string]genhighbay.DecisionStanding
	// inDraft identifies the current option that implements an earlier answer.
	inDraft map[string]*genhighbay.StudioDecisionOption
	// applied identifies choices applied through the current change's queue.
	applied map[string]studioAppliedChoice
	// answers supplies authorization evidence for decisions and linked findings.
	answers map[string]*genhighbay.DecisionAnswerState
	// unfinished marks flows whose open Decisions do not hold up Agreement.
	unfinished map[string]bool
	// removals retains questions omitted from the draft that still need consent.
	removals []*genhighbay.DecisionRemoval
}

// earlierDecision pairs a saved question with the evidence that authorizes it.
type earlierDecision struct {
	// question is shown when this Decision is absent from the evaluated draft.
	question string
	// choice names the source revision and the exact authorized promise.
	choice *genhighbay.RecordedCommitment
	// answer supplies the source's verified answer for the Agreement gate.
	answer *genhighbay.DecisionAnswerState
	// agreed distinguishes an earlier agreement from an answer on a draft.
	agreed bool
}

// decisionBasis records the commitments and outstanding Decisions inherited
// from the exact revisions in a draft's saved order.
type decisionBasis struct {
	// choices provides prior authorization by Decision key.
	choices map[string]earlierDecision
	// owners routes outstanding questions to their earlier proposals.
	owners map[string]*genhighbay.DecisionSource
}

// assessRevisionDecisions reads predecessor designs and the same change's
// earlier answers under the card lock. A question absent from the new
// evaluation can still need an explicit response.
func (c *ControlPlane) assessRevisionDecisions(
	record storedChangeCard, revision storedRevision,
) (revisionDecisionAssessment, error) {
	workflow, err := record.revisionWorkflow(revision)
	if err != nil {
		return revisionDecisionAssessment{}, err
	}
	return c.assessWorkflowDecisions(record, revision, workflow)
}

// assessWorkflowDecisions shares the Agreement decision calculation with callers
// that have already read the selected revision's Story.
func (c *ControlPlane) assessWorkflowDecisions(
	record storedChangeCard, revision storedRevision, workflow *evaluationWorkflow,
) (revisionDecisionAssessment, error) {
	if workflow == nil {
		return revisionDecisionAssessment{}, nil
	}
	basis, err := c.readDecisionBasis(record.owner, changeRevisions(revision.card.BasedOn), false)
	if err != nil {
		return revisionDecisionAssessment{}, err
	}
	if err := record.readEarlierDecisionChoices(revision, basis); err != nil {
		return revisionDecisionAssessment{}, err
	}
	assessment := basis.assessDecisions(revision.card.ChangeID, workflow, revision.decisionAnswers)
	if revision.card.Status != StatusConfirmed && len(revision.card.QuestionCarries) != 0 {
		assessment.carried = make(map[string]*genhighbay.StudioDecisionOption, len(revision.card.QuestionCarries))
		for _, carry := range revision.card.QuestionCarries {
			option := carriedDecisionOption(workflow.Decisions, carry)
			if option == nil {
				return revisionDecisionAssessment{}, fmt.Errorf("the saved carry for question %q has no implemented Story option",
					carry.Previous.QuestionID)
			}
			assessment.carried[carry.DecisionKey] = option
			assessment.inDraft[carry.DecisionKey] = option
		}
	}
	return assessment, nil
}

// readEarlierDecisionChoices includes answers recorded before this revision,
// even when a later draft removed the Decision or changed its options. An
// Agreement saves every answer its design uses. Before the latest one, only
// agreed versions supply answers, because a later proposal can repeat another
// version and replace its saved answers. A declined version left the order, so
// it reads what the decline recorded.
func (record storedChangeCard) readEarlierDecisionChoices(revision storedRevision, basis decisionBasis) error {
	id := revision.card.RequestRevision
	versions := record.versionsThrough(id)
	if len(versions) == 0 {
		record.readDeclinedDecisions(id, basis)
		return nil
	}
	removals := record.acceptedRemovals()
	earlier := versions[:len(versions)-1]
	latestAgreement := -1
	for position, previous := range earlier {
		if _, agreed := record.agreementSummary(previous); agreed {
			latestAgreement = position
		}
	}
	for position, previous := range earlier {
		if _, agreed := record.agreementSummary(previous); agreed || position > latestAgreement {
			if err := record.readDecisionChoices(previous, basis); err != nil {
				return err
			}
		}
		clearAcceptedRemovals(removals[previous], basis.choices)
	}
	clearAcceptedRemovals(removals[id], basis.choices)
	return nil
}

// readDecisionChoices adds the answers recorded on one saved version.
func (record storedChangeCard) readDecisionChoices(version string, basis decisionBasis) error {
	prior, found, err := record.revisionMetadataAt(version)
	if err != nil || !found || len(prior.decisionAnswers) == 0 {
		return err
	}
	workflow, err := record.revisionWorkflow(prior)
	if err != nil || workflow == nil {
		return err
	}
	basis.acceptChoices(prior, workflow.Decisions)
	return nil
}

// readDecisionBasis reads only the designs named by the snapshot being
// evaluated. If Agreement changed the revision digest, the same saved design
// can obtain its authorization from the corresponding agreement.
func (c *ControlPlane) readDecisionBasis(
	owner string, refs []changeRevision, refresh bool,
) (decisionBasis, error) {
	basis := decisionBasis{
		choices: make(map[string]earlierDecision),
		owners:  make(map[string]*genhighbay.DecisionSource),
	}
	for _, ref := range refs {
		record, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return decisionBasis{}, err
		}
		if !found || record.owner != owner {
			return decisionBasis{}, errors.New("an earlier design revision is unavailable")
		}
		prior, found, err := record.revisionMetadataAt(ref.RequestRevision)
		if err != nil {
			return decisionBasis{}, err
		}
		if !found {
			return decisionBasis{}, errors.New("an earlier design revision is unavailable")
		}
		if prior.card.Status != StatusConfirmed && record.agreedRevision() != "" {
			matches, err := sameDesignCommitments(record, ref.RequestRevision, record.agreedRevision())
			if err != nil {
				return decisionBasis{}, err
			}
			if matches {
				prior = record.revisionInForce()
			}
		}
		workflow, err := record.revisionWorkflow(prior)
		if err != nil {
			return decisionBasis{}, err
		}
		if workflow == nil {
			continue
		}
		if prior.card.Status == StatusConfirmed || refresh {
			if err := record.readEarlierDecisionChoices(prior, basis); err != nil {
				return decisionBasis{}, err
			}
			basis.acceptChoices(prior, workflow.Decisions)
		}
		if prior.card.Status != StatusConfirmed {
			source := decisionSourceFor(prior)
			for _, decision := range workflow.Decisions {
				if decision == nil {
					continue
				}
				if _, owns := basis.owners[decision.Key]; owns {
					continue
				}
				previous := basis.choices[decision.Key]
				if previous.choice == nil || optionWithCommitment(decision, previous.choice.Commitment) == nil {
					basis.owners[decision.Key] = source
				}
			}
			for key := range basis.choices {
				if basis.owners[key] == nil && findDecision(workflow.Decisions, key) == nil {
					basis.owners[key] = source
				}
			}
		}
	}
	return basis, nil
}

// acceptChoices remembers commitments only when the exact evaluated option
// can be traced to a verified, non-exploratory answer.
func (b decisionBasis) acceptChoices(prior storedRevision, decisions []*genhighbay.StudioDecision) {
	for _, answer := range prior.decisionAnswers {
		if answer == nil || answer.Status != decisionStatusConfirmed || answer.VerifiedAtRevision == nil || answer.Commitment == nil {
			continue
		}
		decision := findDecision(decisions, answer.DecisionKey)
		if decision == nil {
			continue
		}
		option := optionWithCommitment(decision, *answer.Commitment)
		if option == nil {
			continue
		}
		source := decisionSourceFor(prior)
		// A later revision keeps the original source until the person agrees
		// to that choice.
		before := b.choices[decision.Key]
		agreed := prior.card.Status == StatusConfirmed
		if before.choice != nil && before.choice.Source.ChangeID == source.Source.ChangeID &&
			before.choice.Commitment == *answer.Commitment && (before.agreed || !agreed) {
			continue
		}
		b.choices[decision.Key] = earlierDecision{
			question: decision.Prompt,
			choice: &genhighbay.RecordedCommitment{
				Source: source.Source, Summary: source.Summary,
				Option: option.Label, Commitment: *answer.Commitment,
			},
			answer: answer,
			agreed: agreed,
		}
	}
}

// assessDecisions compares the evaluated options with saved commitments by
// their exact wording, so a reused option label cannot preserve a changed promise.
func (b decisionBasis) assessDecisions(
	changeID string, workflow *evaluationWorkflow, answers []*genhighbay.DecisionAnswerState,
) revisionDecisionAssessment {
	assessment := revisionDecisionAssessment{
		standing: make(map[string]genhighbay.DecisionStanding),
		inDraft:  make(map[string]*genhighbay.StudioDecisionOption),
		answers:  make(map[string]*genhighbay.DecisionAnswerState),
	}
	if workflow == nil {
		return assessment
	}
	assessment.unfinished = uniqueUnfinishedFlowKeys(workflow.Flows)
	for _, answer := range answers {
		if answer != nil {
			assessment.answers[answer.DecisionKey] = answer
		}
	}
	for _, decision := range workflow.Decisions {
		if decision == nil {
			continue
		}
		key := decision.Key
		previous := b.choices[key]
		owner := b.owners[key]
		answer := assessment.answers[key]
		switch {
		case owner != nil:
			assessment.standing[key] = genhighbay.NewDecisionStandingDecideInPredecessor(owner)
		case answer != nil && answer.Status != decisionStatusOptionsUpdated:
			assessment.standing[key] = genhighbay.NewDecisionStandingRecordedHere(&genhighbay.RecordedDecision{})
			if option := appliedFinalizedOption(decision, answer); option != nil {
				assessment.inDraft[key] = option
			} else if answer.Status == decisionStatusConfirmed && answer.Commitment != nil {
				// An answer confirmed directly names what this draft implements,
				// even when an earlier Design update started from custom words.
				if option := optionWithCommitment(decision, *answer.Commitment); option != nil && option.NoStructuralChange {
					assessment.inDraft[key] = option
				}
			}
		case previous.choice == nil || answer != nil &&
			derefStr(answer.Commitment) != previous.choice.Commitment &&
			!previous.agreed && previous.choice.Source.ChangeID == changeID:
			// A newer answer that needs confirmation replaces the choice
			// from an older draft of this proposal.
			assessment.standing[key] = genhighbay.NewDecisionStandingOpen(&genhighbay.OpenDecision{})
		default:
			option := optionWithCommitment(decision, previous.choice.Commitment)
			if option == nil {
				assessment.standing[key] = genhighbay.NewDecisionStandingChangedCommitment(previous.choice)
				continue
			}
			switch {
			case previous.agreed:
				assessment.standing[key] = genhighbay.NewDecisionStandingSettledInPredecessor(previous.choice)
			case previous.choice.Source.ChangeID == changeID:
				assessment.standing[key] = genhighbay.NewDecisionStandingRecordedHere(&genhighbay.RecordedDecision{})
			default:
				assessment.standing[key] = genhighbay.NewDecisionStandingRecordedInProposal(previous.choice)
			}
			assessment.answers[key] = previous.answer
			assessment.inDraft[key] = option
		}
	}
	for key, previous := range b.choices {
		if _, present := assessment.standing[key]; !present {
			standing := genhighbay.NewDecisionStandingOpen(&genhighbay.OpenDecision{})
			if owner := b.owners[key]; owner != nil {
				standing = genhighbay.NewDecisionStandingDecideInPredecessor(owner)
			}
			assessment.standing[key] = standing
			assessment.removals = append(assessment.removals, &genhighbay.DecisionRemoval{
				DecisionKey: key, Prompt: previous.question, Previous: previous.choice,
				Assessment: &genhighbay.DecisionAssessment{Standing: standing},
			})
		}
	}
	slices.SortFunc(assessment.removals, func(a, b *genhighbay.DecisionRemoval) int {
		return cmp.Compare(a.DecisionKey, b.DecisionKey)
	})
	return assessment
}

// acceptedRemovals groups the removals that count by the version that applied
// them, so each ends only a choice recorded up to then.
func (record storedChangeCard) acceptedRemovals() map[string][]*genhighbay.DesignUpdateEditBranchResolveRemoval {
	removals := make(map[string][]*genhighbay.DesignUpdateEditBranchResolveRemoval)
	for _, update := range record.designUpdates {
		applied, ok := update.standingResult()
		if !ok {
			continue
		}
		if response, removal := update.Item.Input.AsResolveRemoval(); removal && response.Action == "remove" {
			removals[applied.RequestRevision] = append(removals[applied.RequestRevision], response)
		}
	}
	return removals
}

// clearAcceptedRemovals ends the exact choices one version was allowed to drop.
func clearAcceptedRemovals(
	removals []*genhighbay.DesignUpdateEditBranchResolveRemoval, choices map[string]earlierDecision,
) {
	for _, response := range removals {
		prior := choices[response.DecisionKey].choice
		if prior != nil && *prior.Source == *response.Previous.Source && prior.Commitment == response.Previous.Commitment {
			delete(choices, response.DecisionKey)
		}
	}
}

// appliedInDraft returns the finalized option implementing the person's
// exploratory draft answer, when assess derived it as in draft. It is the
// one predicate shared by Agreement blocking and by confirm intent recording
// the finalized commitment.
func (a revisionDecisionAssessment) appliedInDraft(
	decision *genhighbay.StudioDecision,
) *genhighbay.StudioDecisionOption {
	if decision == nil {
		return nil
	}
	option := appliedFinalizedOption(decision, a.answers[decision.Key])
	if option == nil || a.inDraft[decision.Key] != option {
		return nil
	}
	return option
}

// question reports whether the person can answer here, independently of
// whether the question blocks Agreement on an unfinished Flow.
func (a revisionDecisionAssessment) question(key string) bool {
	if a.carried[key] != nil {
		return false
	}
	standing := a.standing[key]
	switch standing.Kind() {
	case genhighbay.DecisionStandingKindOpen, genhighbay.DecisionStandingKindChangedCommitment:
		return true
	case genhighbay.DecisionStandingKindRecordedHere:
		answer := a.answers[key]
		return answer.Status == decisionStatusSuperseded && !isDecisionResolvedForAgreement(answer, a.answers)
	default:
		return false
	}
}

// blocks reports whether an existing Decision still prevents Agreement.
func (a revisionDecisionAssessment) blocks(decision *genhighbay.StudioDecision) bool {
	if a.unfinished[decision.FlowKey] || a.carried[decision.Key] != nil {
		return false
	}
	switch a.standing[decision.Key].Kind() {
	case genhighbay.DecisionStandingKindSettledInPredecessor:
		return false
	case genhighbay.DecisionStandingKindRecordedHere:
		if a.appliedInDraft(decision) != nil {
			return false
		}
		return !isDecisionResolvedForAgreement(a.answers[decision.Key], a.answers)
	default:
		return true
	}
}

// decisionSourceFor names the saved revision the person can open.
func decisionSourceFor(revision storedRevision) *genhighbay.DecisionSource {
	return &genhighbay.DecisionSource{
		Source: &genhighbay.ChangeRevision{
			ChangeID: revision.card.ChangeID, RequestRevision: revision.card.RequestRevision,
		},
		Summary: revision.card.Summary,
	}
}
