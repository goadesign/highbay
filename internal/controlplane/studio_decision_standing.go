// This file determines which saved change owns each Decision in an evaluated design.
package controlplane

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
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
	// inherited holds the choices of the requests this design builds on.
	inherited map[string]earlierDecision
	// choices holds those that still stand behind this design, with this
	// change's own earlier choices in place of the ones they replaced.
	choices map[string]earlierDecision
	// dropped holds the earlier choices ended by removals the person accepted
	// on the waiting proposal. A later version can answer the question again.
	dropped map[string]earlierDecision
	// predecessors names the exact earlier revisions that supplied this assessment.
	predecessors []changeRevision
	// predecessorChanged reports that an earlier request no longer matches a proposal's review.
	predecessorChanged bool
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
	// dropped holds the choices that accepted removals ended on the open proposal.
	dropped map[string]earlierDecision
	// owners routes outstanding questions to their earlier proposals.
	owners map[string]*genhighbay.DecisionSource
	// predecessors names the earlier revisions in the order in which they supplied decisions.
	predecessors []changeRevision
	// predecessorChanged reports a revised earlier request during proposal review.
	predecessorChanged bool
}

// decisionBasisUse identifies whether a caller is reviewing, reopening or preparing a design.
type decisionBasisUse int

const (
	// reviewDecisionBasis includes exact matching agreements available to agree with a proposal.
	reviewDecisionBasis decisionBasisUse = iota
	// agreedDecisionBasis reads only the earlier revisions the person agreed to use.
	agreedDecisionBasis
	// refreshDecisionBasis may read a draft's answers as evidence for the Architect.
	refreshDecisionBasis
)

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
	use := reviewDecisionBasis
	if revision.card.Status == StatusConfirmed {
		use = agreedDecisionBasis
	}
	basis, err := c.readDecisionBasis(record.owner, changeRevisions(revision.card.BasedOn), use)
	if err != nil {
		return revisionDecisionAssessment{}, err
	}
	if workflow == nil {
		return revisionDecisionAssessment{
			predecessors: basis.predecessors, predecessorChanged: basis.predecessorChanged,
		}, nil
	}
	inherited := maps.Clone(basis.choices)
	if err := record.readEarlierDecisionChoices(revision, basis); err != nil {
		return revisionDecisionAssessment{}, err
	}
	assessment := basis.assessDecisions(revision.card.ChangeID, workflow, revision.decisionAnswers)
	assessment.inherited, assessment.choices, assessment.dropped = inherited, basis.choices, basis.dropped
	assessment.predecessors, assessment.predecessorChanged = basis.predecessors, basis.predecessorChanged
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

// readEarlierDecisionChoices adds this change's choices that stood behind the
// revision, even when a later draft removed the Decision or changed its
// options. Agreed and declined versions read what the person's decision saved.
// Only the open proposal reads its versions' current answers.
func (record storedChangeCard) readEarlierDecisionChoices(revision storedRevision, basis decisionBasis) error {
	id := revision.card.RequestRevision
	if !slices.Contains(record.openVersions(), id) {
		return record.readSettledDecisions(revision, basis)
	}
	return record.readOpenDecisions(basis, func(version string) bool { return version != id })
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

// readDecisionBasis reads the earlier revisions in order. Review can use a
// current agreement that keeps a proposal's design. A saved Agreement uses
// only the exact revisions it recorded.
func (c *ControlPlane) readDecisionBasis(
	owner string, refs []changeRevision, use decisionBasisUse,
) (decisionBasis, error) {
	basis := decisionBasis{
		choices: make(map[string]earlierDecision),
		dropped: make(map[string]earlierDecision),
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
		if use == reviewDecisionBasis || use == refreshDecisionBasis && prior.card.Status != StatusConfirmed {
			state, err := record.earlierRequestState(ref, StatusNeedsConfirmation)
			if err != nil {
				return decisionBasis{}, err
			}
			if _, agreed := state.AsAgreed(); agreed {
				prior = record.revisionInForce()
			}
			if _, revised := state.AsRevised(); revised {
				basis.predecessorChanged = true
			}
		}
		basis.predecessors = append(basis.predecessors, changeRevision{
			ChangeID: ref.ChangeID, RequestRevision: prior.card.RequestRevision,
		})
		workflow, err := record.revisionWorkflow(prior)
		if err != nil {
			return decisionBasis{}, err
		}
		if workflow == nil {
			continue
		}
		if prior.card.Status == StatusConfirmed || use == refreshDecisionBasis {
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
		if !finalizedAnswer(answer) {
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
		before := b.choices[decision.Key]
		agreed := prior.card.Status == StatusConfirmed
		if agreed {
			authorization := decisionChangeFor(prior.decisionChanges, decision.Key)
			source.Source = authorization.authorizationSource(prior.card)
		} else if before.choice != nil && before.choice.Source.ChangeID == source.Source.ChangeID &&
			before.choice.Commitment == *answer.Commitment {
			// A draft cannot replace the authorization of an unchanged choice.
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

// clearAcceptedRemovals ends the exact choices one version was allowed to drop.
func clearAcceptedRemovals(
	removals []*genhighbay.DesignUpdateEditBranchResolveRemoval, choices map[string]earlierDecision,
) {
	for _, response := range removals {
		source := response.Previous.Source
		endExactChoice(choices, response.DecisionKey, changeRevision{
			ChangeID: source.ChangeID, RequestRevision: source.RequestRevision,
		}, response.Previous.Commitment)
	}
}

// endExactChoice ends a choice only when its source and promise both match, so
// another request's newer choice for the same Decision stays.
func endExactChoice(
	choices map[string]earlierDecision, key string, source changeRevision, commitment string,
) {
	prior := choices[key].choice
	if prior != nil && prior.Commitment == commitment &&
		prior.Source.ChangeID == source.ChangeID && prior.Source.RequestRevision == source.RequestRevision {
		delete(choices, key)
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
