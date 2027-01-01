// This file computes the identity of a saved Change Card revision from its
// agreed content, Story summary, owner, and evaluated design inputs.
package controlplane

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// canonicalStudioChoice records the finalized option and promise the owner agreed to.
	canonicalStudioChoice struct {
		// DecisionKey identifies the choice within the evaluated Story.
		DecisionKey string `json:"decision_key"`
		// Answer is the selected option shown when the agreement is reopened.
		Answer string `json:"answer"`
		// Commitment is the exact promise the owner authorized.
		Commitment string `json:"commitment"`
	}

	// canonicalUnfinishedAnswer records what the owner answered where the agreed
	// design does not yet implement it. It authorizes nothing.
	canonicalUnfinishedAnswer struct {
		// DecisionKey identifies the choice within the evaluated Story.
		DecisionKey string `json:"decision_key"`
		// Answer holds the owner's own words, or the label of the chosen option.
		Answer string `json:"answer"`
		// Commitment is the chosen option's promise. Own words have none.
		Commitment string `json:"commitment,omitempty"`
	}

	// canonicalAnswerPair is a deterministic key/value entry for JSON hashing.
	canonicalAnswerPair struct {
		// ID is the ambiguity question ID.
		ID string `json:"id"`
		// Answer is the selected option value.
		Answer string `json:"answer"`
	}

	// canonicalDepPair is a deterministic module/digest entry hashed into
	// RequestRevision when a 4-layer revision binds transitive DesignDeps.
	canonicalDepPair struct {
		// Module is the Go module path loaded by the design packages.
		Module string `json:"module"`
		// Digest is "<effective_version_or_replace>#<go_sum_digest>".
		Digest string `json:"digest"`
	}

	// canonicalReconciledAgreement identifies the old agreement and the exact
	// project commit whose evaluated design supports a replacement agreement.
	canonicalReconciledAgreement struct {
		// ProjectCommit is the evaluated project source that includes the earlier landings.
		ProjectCommit string `json:"project_commit"`
		// RequestRevision identifies the agreement whose earlier dependencies landed.
		RequestRevision string `json:"request_revision"`
	}

	// canonicalCardRevision is the canonical JSON structure hashed to produce
	// RequestRevision without delimiter ambiguity.
	canonicalCardRevision struct {
		// QuestionCarries binds Agreement to the exact earlier answer and Story option shown.
		QuestionCarries []*genhighbay.QuestionCarry `json:",omitempty"`
		// ChangeID is the Change Card identifier.
		ChangeID string `json:"change_id"`
		// Owner is the authenticated creator principal ID.
		Owner string `json:"owner"`
		// Status is the Change Card status.
		Status string `json:"status"`
		// Prompt is the change's complete feature request as this revision
		// states it.
		Prompt string `json:"prompt"`
		// DesignCommit is the private Git commit containing the evaluated files.
		DesignCommit string `json:"design_commit"`
		// DesignDeps is the sorted slice of transitive design dependency digests,
		// omitted when empty so pre-cutover fixtures retain exact digests.
		DesignDeps []canonicalDepPair `json:"design_deps,omitempty"`
		// DependencyReview binds both versions of each visibly changed manifest.
		DependencyReview *savedDependencyReview `json:"dependency_review,omitempty"`
		// BasedOn identifies the earlier design revisions used to prepare a proposal.
		BasedOn []changeRevision `json:"based_on,omitempty"`
		// AgreementBasis identifies the earlier agreements and still-waiting drafts
		// accepted at confirmation. Older dependent agreements did not bind this
		// distinction and cannot be read as agreements with these semantics.
		AgreementBasis []changeRevision `json:"agreement_basis,omitempty"`
		// Stories is the ordered slice of evaluated domain Stories adopted for
		// this revision.
		Stories []designeval.StorySummary `json:"stories"`
		// Summary is the plain-English summary.
		Summary string `json:"summary"`
		// Ambiguities is the ordered slice of surfaced domain questions.
		Ambiguities []*genhighbay.AmbiguityQuestion `json:"ambiguities"`
		// Answers is the key-sorted slice of confirmed ambiguity answers.
		Answers []canonicalAnswerPair `json:"answers"`
		// Examples is the ordered slice of confirmed example checks.
		Examples []*genhighbay.AcceptanceExample `json:"examples"`
		// PreservedBehaviors is the ordered slice of preserved contract invariants.
		PreservedBehaviors []string `json:"preserved_behaviors"`
		// ConfirmedBy is the authenticated principal ID that confirmed the card.
		ConfirmedBy string `json:"confirmed_by"`
		// StudioChoices holds the choices finalized at Agreement, in Decision key order.
		StudioChoices []canonicalStudioChoice `json:"studio_choices,omitempty"`
		// UnfinishedAnswers holds the other answers saved with the agreement, in
		// Decision key order, so later answers cannot replace them under its ID.
		UnfinishedAnswers []canonicalUnfinishedAnswer `json:"unfinished_answers,omitempty"`
		// DecisionChanges binds the earlier choices that ended or that this change
		// still holds without using them in the agreed design.
		DecisionChanges []savedDecisionChange `json:"decision_changes,omitempty"`
		// Architecture binds the inspected architecture choice when the owner is offered one.
		Architecture *architectureRevisionIdentity `json:"architecture_choice,omitempty"`
		// ReviewedProjectCommit binds the owner's selected project source for a refreshed proposal.
		ReviewedProjectCommit string `json:"reviewed_project_commit,omitempty"`
		// ReconciledAgreement binds the published proof to the prior agreement and evaluated source.
		ReconciledAgreement *canonicalReconciledAgreement `json:"reconciled_agreement,omitempty"`
	}
)

// computeCanonicalRevision computes a collision-free SHA-256 hex digest over
// the canonical JSON encoding of the ChangeCard, its owner principal, and
// its inspected design source without transitive DesignDeps.
func computeCanonicalRevision(card *genhighbay.ChangeCard, owner, designCommit string) (string, error) {
	return computeCanonicalRevisionWithDeps(card, owner, designCommit, nil)
}

// computeCanonicalRevisionWithDeps computes a collision-free SHA-256 hex digest
// over the canonical JSON encoding of card, owner, designCommit, and (when
// non-empty) key-sorted transitive DesignDeps.
func computeCanonicalRevisionWithDeps(
	card *genhighbay.ChangeCard,
	owner, designCommit string,
	designDeps map[string]string,
) (string, error) {
	return computeCanonicalRevisionWithStories(card, owner, designCommit, designDeps,
		canonicalStorySummariesFromItems(card.Stories), nil)
}

// computeCanonicalRevisionWithStories binds the saved card and Story to their
// revision. A confirmed card also binds its finalized Studio choices.
func computeCanonicalRevisionWithStories(
	card *genhighbay.ChangeCard,
	owner, designCommit string,
	designDeps map[string]string,
	stories []designeval.StorySummary,
	decisionAnswers []*genhighbay.DecisionAnswerState,
) (string, error) {
	return computeCanonicalRevisionWithEvidence(
		card, owner, designCommit, designDeps, stories, decisionAnswers, nil, nil, nil, nil,
	)
}

// computeCanonicalRevisionWithEvidence binds changed dependency manifests, the
// architecture choice and any project commit explicitly selected for this review.
func computeCanonicalRevisionWithEvidence(
	card *genhighbay.ChangeCard,
	owner, designCommit string,
	designDeps map[string]string,
	stories []designeval.StorySummary,
	decisionAnswers []*genhighbay.DecisionAnswerState,
	decisionChanges []savedDecisionChange,
	dependencyReview *savedDependencyReview,
	architecture *architectureRevisionIdentity,
	madeFrom *madeFromSnapshot,
) (string, error) {
	if dependencyReview != nil && len(dependencyReview.Files) == 0 {
		dependencyReview = nil
	}
	stories = cloneStorySummaries(stories)
	// Examples belong to the Studio evaluation, outside the Story summary
	// hashed in request_revision.
	for _, story := range stories {
		for i := range story.Flows {
			story.Flows[i].ExampleIDs = nil
		}
	}
	keys := make([]string, 0, len(card.Answers))
	for k := range card.Answers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	answers := make([]canonicalAnswerPair, 0, len(keys))
	for _, k := range keys {
		answers = append(answers, canonicalAnswerPair{
			ID:     k,
			Answer: card.Answers[k],
		})
	}
	var deps []canonicalDepPair
	if len(designDeps) > 0 {
		depKeys := make([]string, 0, len(designDeps))
		for k := range designDeps {
			depKeys = append(depKeys, k)
		}
		slices.Sort(depKeys)
		deps = make([]canonicalDepPair, 0, len(depKeys))
		for _, k := range depKeys {
			deps = append(deps, canonicalDepPair{
				Module: k,
				Digest: designDeps[k],
			})
		}
	}
	var confirmedBy string
	if card.ConfirmedBy != nil {
		confirmedBy = *card.ConfirmedBy
	}
	payload := canonicalCardRevision{
		QuestionCarries:       card.QuestionCarries,
		ChangeID:              card.ChangeID,
		Owner:                 owner,
		Status:                card.Status,
		Prompt:                card.Prompt,
		DesignCommit:          designCommit,
		DesignDeps:            deps,
		DependencyReview:      dependencyReview,
		Stories:               stories,
		Summary:               card.Summary,
		Ambiguities:           card.Ambiguities,
		Answers:               answers,
		Examples:              card.Examples,
		PreservedBehaviors:    card.PreservedBehaviors,
		ConfirmedBy:           confirmedBy,
		Architecture:          architecture,
		ReviewedProjectCommit: madeFrom.reviewedProjectCommit(),
		DecisionChanges:       decisionChanges,
	}
	if madeFrom != nil && madeFrom.ReconcilesAgreement != "" {
		payload.ReconciledAgreement = &canonicalReconciledAgreement{
			ProjectCommit: madeFrom.projectCommit(), RequestRevision: madeFrom.ReconcilesAgreement,
		}
	}
	if card.Status == StatusConfirmed {
		payload.AgreementBasis = changeRevisions(card.BasedOn)
		payload.StudioChoices = finalizedStudioChoices(decisionAnswers)
		payload.UnfinishedAnswers = unfinishedAnswers(decisionAnswers)
	} else {
		payload.BasedOn = changeRevisions(card.BasedOn)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical change card revision: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// confirmedRevisionIdentity selects the source and computes the Agreement ID.
// Drop recovery can keep the pinned source when the card and design requirements
// match. Each choice still contributes to the Agreement ID at that source.
// An identical restoration writes the original Agreement's own authorizations
// back into decisionChanges without linking that Agreement to itself.
func (record storedChangeCard) confirmedRevisionIdentity(
	card *genhighbay.ChangeCard, base *storedRevision,
	choices []*genhighbay.DecisionAnswerState, decisionChanges []savedDecisionChange, recoversDroppedAgreement bool,
) (string, error) {
	if recoversDroppedAgreement && base.designCommit != record.designCommit &&
		sameDependencyReview(base.dependencyReview, record.dependencyReview) {
		// Compare the card terms independently of the Studio choices. The
		// recovery gate has already checked the authored files and dependencies.
		current, err := computeCanonicalRevisionWithStories(
			record.card, record.owner, record.designCommit, record.designDeps, record.stories, nil,
		)
		if err != nil {
			return "", err
		}
		recovered, err := computeCanonicalRevisionWithStories(
			card, record.owner, record.designCommit, base.designDeps, base.stories, nil,
		)
		if err != nil {
			return "", err
		}
		if recovered == current {
			base.designCommit = record.designCommit
		}
	}
	revisionOf := func(changes []savedDecisionChange) (string, error) {
		return computeCanonicalRevisionWithEvidence(
			card, record.owner, base.designCommit, base.designDeps, base.stories, choices, changes,
			base.dependencyReview, base.architectureReview.revisionIdentity(base.baselineCommit), base.madeFrom,
		)
	}
	var latest savedDecisionChange
	for _, change := range decisionChanges {
		if change.AuthorizedDraft > latest.AuthorizedDraft {
			latest = change
		}
	}
	// Only the Agreement that issued the newest authorization could have
	// supplied a choice itself. It could carry older choices, but no earlier
	// Agreement could have carried the newest one.
	if source := latest.AuthorizationRevision; source != "" {
		restored := slices.Clone(decisionChanges)
		for i := range restored {
			if restored[i].AuthorizationRevision == source {
				restored[i].AuthorizationRevision = ""
			}
		}
		revision, err := revisionOf(restored)
		if err != nil {
			return "", err
		}
		if revision == source {
			copy(decisionChanges, restored)
			return revision, nil
		}
	}
	return revisionOf(decisionChanges)
}

// finalizedStudioChoices selects finalized promises from the recorded choices.
// The ID ignores order and the addresses used to review or verify each choice.
func finalizedStudioChoices(answers []*genhighbay.DecisionAnswerState) []canonicalStudioChoice {
	var choices []canonicalStudioChoice
	for _, answer := range answers {
		if !finalizedAnswer(answer) {
			continue
		}
		choices = append(choices, canonicalStudioChoice{
			DecisionKey: answer.DecisionKey,
			Answer:      answer.Answer,
			Commitment:  *answer.Commitment,
		})
	}
	slices.SortFunc(choices, func(a, b canonicalStudioChoice) int {
		return cmp.Compare(a.DecisionKey, b.DecisionKey)
	})
	return choices
}

// unfinishedAnswers selects every recorded answer that is not finalized. The ID
// ignores their order, status and the versions that recorded them.
func unfinishedAnswers(answers []*genhighbay.DecisionAnswerState) []canonicalUnfinishedAnswer {
	var unfinished []canonicalUnfinishedAnswer
	for _, answer := range answers {
		if answer == nil || finalizedAnswer(answer) {
			continue
		}
		unfinished = append(unfinished, canonicalUnfinishedAnswer{
			DecisionKey: answer.DecisionKey,
			Answer:      answer.Answer,
			Commitment:  derefStr(answer.Commitment),
		})
	}
	slices.SortFunc(unfinished, func(a, b canonicalUnfinishedAnswer) int {
		return cmp.Compare(a.DecisionKey, b.DecisionKey)
	})
	return unfinished
}

// finalizedAnswer reports whether the design implements the promise the owner
// authorized with this answer.
func finalizedAnswer(answer *genhighbay.DecisionAnswerState) bool {
	return answer != nil && answer.Status == decisionStatusConfirmed &&
		answer.VerifiedAtRevision != nil && answer.Commitment != nil
}
