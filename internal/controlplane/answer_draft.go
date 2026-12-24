// This file records the answers a user chooses on a Change Card's latest
// revision before confirming it, reports them on every read of the change,
// and holds revise_change to the answers the user is waiting for.

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// RequestedAnswer is one answer of a revise_answers request with the text
	// of the question it answers. SendTeamMessage hands these to the team
	// owner, in question order, so the guide can edit the question that owns
	// an answer the person is waiting to have implemented.
	RequestedAnswer struct {
		// QuestionID is the stable ID of the question the person answered.
		QuestionID string
		// Question is the question's text on the revision the user answered.
		Question string
		// Answer is the user's answer: one of the question's options, or the
		// user's own text.
		Answer string
		// Option reports that Answer is one of the question's options, which
		// the Architect wrote; otherwise Answer is the user's own text.
		Option bool
		// Implemented reports that the revision already accepts Answer, so
		// the guide has nothing to change for it.
		Implemented bool
	}

	// answerDraft holds the answers the user chose on a change's latest
	// revision and has not confirmed. SendTeamMessage records them from a
	// revise_answers context once its message is posted. Each answer is
	// either one the revision already accepts (acceptsAnswer), which reads
	// report in draft_answers, or one the user is waiting for the guide to
	// implement, which reads report in pending_answers. revise_change is held
	// to both (checkRecordedAnswers) and carries the answers over to the
	// questions it keeps; confirming the revision or declining the proposal
	// drops them.
	answerDraft struct {
		// baseRevision is the request_revision the answers were chosen on. It
		// is always the change's latest revision: the proposal's when one
		// waits, otherwise the card's.
		baseRevision string
		// answers maps the base revision's question IDs to the user's answer:
		// one of the question's options, or the user's own text.
		answers map[string]string
		// earlier keeps changed or removed draft choices until the person answers
		// again or the draft restores the original choice.
		earlier []earlierDraftAnswer
		// removals are completed Design updates whose consent still applies
		// to this proposal. Declining or confirming drops these references.
		removals []string
		// keptExamples maps an agreed example's ID to its exact agreed
		// content the person chose to keep while the proposal still drops
		// or edits it.
		keptExamples map[string]keptExample
		// exampleAccepts are completed Design updates whose consent accepts
		// a dropped or edited agreed example on this proposal. Declining
		// or confirming drops these references.
		exampleAccepts []string
		// keptPreserved holds agreed preserved-behavior texts the person
		// chose to keep while the proposal still drops them.
		keptPreserved []string
		// preservedAccepts are completed Design updates whose consent
		// accepts dropping an agreed preserved behavior on this proposal.
		preservedAccepts []string
	}

	// keptExample is the exact agreed content of one acceptance example.
	keptExample struct {
		// Scenario is the agreed scenario text.
		Scenario string `json:"scenario"`
		// InputSummary is the agreed input and starting state.
		InputSummary string `json:"input_summary"`
		// ExpectedOutcome is the agreed expected outcome.
		ExpectedOutcome string `json:"expected_outcome"`
		// VerificationKind is the agreed evaluator classification.
		VerificationKind string `json:"verification_kind"`
	}

	// earlierDraftAnswer holds the choice and the question the person answered
	// before a later proposal changed its options or removed it.
	earlierDraftAnswer struct {
		// Source identifies the revision on which the person answered.
		Source genhighbay.ChangeRevision `json:"source"`
		// Summary is the title of that proposal.
		Summary string `json:"summary"`
		// Question is the saved question and its original options.
		Question *genhighbay.AmbiguityQuestion `json:"question"`
		// Answer is the accepted option exactly as the person chose it.
		Answer string `json:"answer"`
	}
)

// reportLatest completes the caller's copy of the revision in force with its
// review record, any waiting proposal, and the answers the user has chosen
// on the latest revision. A proposal's design comparison reads its saved commits.
func (c *ControlPlane) reportLatest(ctx context.Context, record storedChangeCard, out *genhighbay.ChangeCard) error {
	out.EarlierAnswerReviews = []*genhighbay.EarlierAnswerReview{}
	out.EarlierExampleReviews = []*genhighbay.EarlierExampleReview{}
	out.EarlierPreservedReviews = []*genhighbay.EarlierPreservedReview{}
	out.QuestionCarries = nonNilSlice(out.QuestionCarries)
	out.EarlyAgreementReview = earlyAgreementReviewItem(record.earlyAgreementReview)
	if record.skepticStatus != "" {
		s := record.skepticStatus
		out.SkepticStatus = &s
	}
	findings := record.skepticFindings
	if record.card.Status == StatusConfirmed {
		findings = record.agreementFindingsWithFollowup(record.revisionInForce())
	} else {
		findings = record.skepticFindingsOnRevision(record.revisionInForce(), findings)
	}
	if len(findings) > 0 || record.skepticStatus != "" {
		out.SkepticFindings = nonNilSlice(cloneSkepticFindings(findings))
	}
	if record.proposed == nil {
		out.DraftAnswers, out.PendingAnswers = record.answers.views(out.Ambiguities)
		out.EarlierAnswerReviews = record.earlierAnswerReviews()
		out.EarlierExampleReviews = record.earlierExampleReviews()
		out.EarlierPreservedReviews = record.earlierPreservedReviews()
		return nil
	}
	proposal, err := c.proposedRevisionItem(ctx, record)
	if err != nil {
		return err
	}
	out.ProposedRevision = proposal
	return nil
}

// checkRecordedAnswers refuses a revision of base, with questions next, that
// goes against an answer in draft, the answers the user chose on base. An
// answer base does not accept is one the user is waiting for: the revision
// must keep that question, which its unchanged ID shows, and name the answer
// as its draft option. An answer base accepts must still be accepted when the
// revision keeps its question, so a revision made from an earlier request
// cannot bring back an answer the user has since replaced; the revision may
// still remove that question. The error lists every such answer in question
// order.
func checkRecordedAnswers(
	base *genhighbay.ChangeCard, draft *answerDraft, next []*genhighbay.AmbiguityQuestion,
	carries []*genhighbay.QuestionCarry,
) error {
	if draft == nil {
		return nil
	}
	var waiting, replaced []string
	for _, q := range base.Ambiguities {
		answer, ok := draft.answers[q.ID]
		if !ok {
			continue
		}
		named := fmt.Sprintf("%q: %q", q.Question, answer)
		if carry := carriedQuestion(carries, q.ID); carry != nil {
			if carry.Previous.Answer != answer {
				replaced = append(replaced, named)
			}
			continue
		}
		kept := questionByID(next, q.ID)
		switch {
		case !acceptsAnswer(q, answer):
			if kept == nil || kept.DraftOption == nil || *kept.DraftOption != answer {
				waiting = append(waiting, named)
			}
		case kept != nil && !acceptsAnswer(kept, answer):
			replaced = append(replaced, named)
		}
	}
	var problems []string
	if len(waiting) > 0 {
		problems = append(problems, "the user is waiting for the draft to implement these answers and this revision does not (question: answer): "+
			strings.Join(waiting, "; ")+
			"; edit each saved question by ID, include the answer in its options and set its draft_option to it")
	}
	if len(replaced) > 0 {
		problems = append(problems, "this revision keeps these questions but no longer accepts the answer the user chose on the page (question: answer): "+
			strings.Join(replaced, "; ")+
			"; keep each answer among the question's options and as what the draft implements")
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; ") +
		"; when the user has since asked for something else, ask them to choose or type the new answer on the page first")
}

// carriedAnswers returns the answers next, the revision made from base,
// starts with. An answer the user chose on base, its confirmed answers
// overlaid with draft, carries over when next keeps the question (the ID is
// unchanged), accepts the answer, and offers no choice the user has not
// decided between: either the answer is one the user was waiting for, which
// this revision implements, or next adds no option to the question beside
// that answer. A question that gained other options stays open, so the user
// decides again with them in view. It returns nil when none carries over.
func carriedAnswers(
	base *genhighbay.ChangeCard, record storedChangeCard, next *genhighbay.ChangeCard,
) *answerDraft {
	draft := record.answers
	chosen := maps.Clone(base.Answers)
	if chosen == nil {
		chosen = map[string]string{}
	}
	if draft != nil {
		maps.Copy(chosen, draft.answers)
	}
	carried := make(map[string]string, len(chosen))
	for _, q := range next.Ambiguities {
		answer, ok := chosen[q.ID]
		if !ok || !acceptsAnswer(q, answer) {
			continue
		}
		asked := questionByID(base.Ambiguities, q.ID)
		if !offersAnotherOption(asked, q, answer) || !acceptsAnswer(asked, answer) {
			carried[q.ID] = answer
		}
	}
	result := &answerDraft{baseRevision: next.RequestRevision, answers: carried}
	if draft != nil {
		for _, updateID := range draft.removals {
			update := record.designUpdate(updateID)
			choice, _ := update.Item.Input.AsResolveQuestionAnswer()
			if questionByID(next.Ambiguities, choice.Previous.QuestionID) == nil {
				result.removals = append(result.removals, updateID)
			}
		}
		// Accepted example and preserved-behavior changes carry over
		// unconditionally: their checks match the exact agreed and
		// proposed texts, so a later revision that restores the agreed
		// text or edits differently simply stops matching.
		result.exampleAccepts = append(result.exampleAccepts, draft.exampleAccepts...)
		result.preservedAccepts = append(result.preservedAccepts, draft.preservedAccepts...)
		for id, kept := range draft.keptExamples {
			if current := exampleByID(next.Examples, id); current != nil && kept.matches(current) {
				continue
			}
			if result.keptExamples == nil {
				result.keptExamples = make(map[string]keptExample)
			}
			result.keptExamples[id] = kept
		}
		for _, text := range draft.keptPreserved {
			if !slices.Contains(next.PreservedBehaviors, text) {
				result.keptPreserved = append(result.keptPreserved, text)
			}
		}
		for _, previous := range draft.earlier {
			id := previous.Question.ID
			if draft.answers[id] != "" || carriedQuestion(next.QuestionCarries, id) != nil {
				continue
			}
			if earlierQuestionChange(previous.Question, questionByID(next.Ambiguities, id), previous.Answer) == "" {
				result.answers[id] = previous.Answer
				continue
			}
			result.earlier = append(result.earlier, previous)
		}
		for _, q := range base.Ambiguities {
			answer := draft.answers[q.ID]
			if answer == "" || record.card.Answers[q.ID] == answer || result.answers[q.ID] != "" ||
				carriedQuestion(next.QuestionCarries, q.ID) != nil {
				continue
			}
			result.earlier = append(result.earlier, earlierDraftAnswer{
				Source:  genhighbay.ChangeRevision{ChangeID: base.ChangeID, RequestRevision: base.RequestRevision},
				Summary: base.Summary, Question: q, Answer: answer,
			})
		}
	}
	if len(result.answers)+len(result.earlier)+len(result.removals)+len(result.keptExamples)+
		len(result.exampleAccepts)+len(result.keptPreserved)+len(result.preservedAccepts) == 0 {
		return nil
	}
	return result
}

// earlierAnswerReviews shows what the current proposal changes about
// earlier answers from the revision in force and from unconfirmed drafts.
// A new answer supersedes the old one.
func (record storedChangeCard) earlierAnswerReviews() []*genhighbay.EarlierAnswerReview {
	result := []*genhighbay.EarlierAnswerReview{}
	draft := record.answers
	if draft != nil {
		current := record.latest().card.Ambiguities
		for _, previous := range draft.earlier {
			change := earlierQuestionChange(previous.Question, questionByID(current, previous.Question.ID), previous.Answer)
			result = append(result, &genhighbay.EarlierAnswerReview{
				Change: change,
				Previous: &genhighbay.RecordedQuestionAnswer{
					Source: &previous.Source, Summary: previous.Summary,
					QuestionID: previous.Question.ID, Question: previous.Question.Question, Answer: previous.Answer,
				},
			})
		}
	}
	if record.proposed == nil {
		return result
	}
	current := record.proposed.card.Ambiguities
	agreed := record.card
	for _, previous := range agreed.Ambiguities {
		answer := agreed.Answers[previous.ID]
		if answer == "" || carriedQuestion(record.proposed.card.QuestionCarries, previous.ID) != nil {
			continue
		}
		if draft != nil && draft.answers[previous.ID] != "" {
			continue
		}
		if slices.ContainsFunc(result, func(review *genhighbay.EarlierAnswerReview) bool {
			return review.Previous.QuestionID == previous.ID
		}) {
			continue
		}
		change := earlierQuestionChange(previous, questionByID(current, previous.ID), answer)
		if change == "" || change == "removed" && record.acceptedQuestionRemoval(previous.ID, agreed.RequestRevision, answer) {
			continue
		}
		result = append(result, &genhighbay.EarlierAnswerReview{
			Change: change,
			Previous: &genhighbay.RecordedQuestionAnswer{
				Source: &genhighbay.ChangeRevision{
					ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
				},
				Summary: agreed.Summary, QuestionID: previous.ID, Question: previous.Question, Answer: answer,
			},
		})
	}
	return result
}

// earlierQuestionChange identifies why the earlier answer needs a new decision.
func earlierQuestionChange(previous, current *genhighbay.AmbiguityQuestion, answer string) string {
	switch {
	case current == nil:
		return "removed"
	case !acceptsAnswer(current, answer):
		return "changed_answer"
	case offersAnotherOption(previous, current, answer):
		return "new_options"
	default:
		return ""
	}
}

// earlierQuestionReview finds the active review of an earlier answer by its saved ID.
func (record storedChangeCard) earlierQuestionReview(id string) *genhighbay.EarlierAnswerReview {
	for _, review := range record.earlierAnswerReviews() {
		if review.Previous.QuestionID == id {
			return review
		}
	}
	return nil
}

// prepareEarlierQuestionAnswer binds a response to the recorded answer and
// accepts only the actions available on the question the person opened.
func prepareEarlierQuestionAnswer(
	card *genhighbay.ChangeCard, review *genhighbay.EarlierAnswerReview, answer genhighbay.DecisionChoice,
) (preparedDecisionSubmission, error) {
	question := questionByID(card.Ambiguities, review.Previous.QuestionID)
	var response genhighbay.QuestionAnswerResponse
	switch answer.Kind() {
	case genhighbay.DecisionChoiceKindResolveRemoval:
		action, _ := answer.AsResolveRemoval()
		switch action.Action {
		case "keep":
			response = genhighbay.NewQuestionAnswerResponseKeep(&genhighbay.RetainQuestionAnswer{})
		case "remove":
			if question != nil {
				return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose an answer to the question still in the proposal"))
			}
			response = genhighbay.NewQuestionAnswerResponseRemove(&genhighbay.DropAnsweredQuestion{})
		}
	case genhighbay.DecisionChoiceKindSelectedOption:
		selected, _ := answer.AsSelectedOption()
		if question == nil || !slices.Contains(question.Options, string(selected)) {
			return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose an option on the current question"))
		}
		response = genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: string(selected)})
	case genhighbay.DecisionChoiceKindCustomAnswer:
		words, _ := answer.AsCustomAnswer()
		if question == nil || strings.TrimSpace(string(words)) == "" {
			return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("give an answer to the current question"))
		}
		response = genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: normalizedAnswer(question, string(words))})
	}
	if err := response.Validate(); err != nil {
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose a response shown for this question"))
	}
	return preparedDecisionSubmission{edit: genhighbay.NewDesignUpdateEditResolveQuestionAnswer(
		&genhighbay.DesignUpdateEditBranchResolveQuestionAnswer{Previous: review.Previous, Response: response},
	)}, nil
}

// acceptedQuestionRemoval reads only the completed approvals retained by
// this proposal. Consent to one answer does not approve dropping another.
func (record storedChangeCard) acceptedQuestionRemoval(id, revision, answer string) bool {
	if record.answers == nil {
		return false
	}
	for _, updateID := range record.answers.removals {
		update := record.designUpdate(updateID)
		choice, _ := update.Item.Input.AsResolveQuestionAnswer()
		previous := choice.Previous
		if previous.QuestionID == id && previous.Source.RequestRevision == revision && previous.Answer == answer {
			return true
		}
	}
	return false
}

// recordAppliedQuestionAnswer makes the verified response visible on the
// replacement proposal. The active draft retains only answers and approvals it uses.
func recordAppliedQuestionAnswer(
	draft *answerDraft, revision, updateID string, response *genhighbay.DesignUpdateEditBranchResolveQuestionAnswer,
) *answerDraft {
	if draft == nil {
		draft = &answerDraft{baseRevision: revision, answers: map[string]string{}}
	}
	id := response.Previous.QuestionID
	draft.earlier = slices.DeleteFunc(draft.earlier, func(previous earlierDraftAnswer) bool {
		return previous.Question.ID == id
	})
	switch response.Response.Kind() {
	case genhighbay.QuestionAnswerResponseKindRemove:
		draft.removals = append(draft.removals, updateID)
	case genhighbay.QuestionAnswerResponseKindKeep:
		draft.answers[id] = response.Previous.Answer
	case genhighbay.QuestionAnswerResponseKindChoose:
		choice, _ := response.Response.AsChoose()
		draft.answers[id] = choice.Answer
	}
	return draft
}

// offersAnotherOption reports whether a revision added an alternative that
// the person did not see before choosing their answer.
func offersAnotherOption(previous, current *genhighbay.AmbiguityQuestion, answer string) bool {
	return slices.ContainsFunc(current.Options, func(option string) bool {
		return option != answer && !slices.Contains(previous.Options, option)
	})
}

// normalizedAnswer returns answer as the page's text is recorded for q: the
// option it equals ignoring surrounding whitespace, so typing an option
// chooses it, and otherwise the text without surrounding whitespace. A
// revision can then always offer a recorded answer as an option: options that
// differ only in such whitespace are refused.
func normalizedAnswer(q *genhighbay.AmbiguityQuestion, answer string) string {
	trimmed := strings.TrimSpace(answer)
	for _, option := range q.Options {
		if strings.TrimSpace(option) == trimmed {
			return option
		}
	}
	return trimmed
}

// acceptsAnswer reports whether confirm_intent accepts answer for q as the
// revision stands: it is one of q's options, and is q's draft option when q
// names one.
func acceptsAnswer(q *genhighbay.AmbiguityQuestion, answer string) bool {
	return slices.Contains(q.Options, answer) && (q.DraftOption == nil || *q.DraftOption == answer)
}

// questionByID returns the question of questions with the given ID, or nil.
func questionByID(
	questions []*genhighbay.AmbiguityQuestion, id string,
) *genhighbay.AmbiguityQuestion {
	for _, q := range questions {
		if q.ID == id {
			return q
		}
	}
	return nil
}

// requestedAnswers checks the answers of a revise_answers request against the
// latest revision of the change p names, which p.RequestRevision must name.
// It returns them in question order with their question text, each marked
// with whether that revision already accepts it, and as a map by question ID
// for recordAnswers, in both forms as normalizedAnswer records them. Only the
// change's owner may send answers; there must be at least one, a rule the
// page's generated request types cannot state, and each must be for a
// question of that revision. It changes nothing: SendTeamMessage records the
// answers with recordAnswers once their message is posted.
func (c *ControlPlane) requestedAnswers(
	principal Principal, p *genhighbay.DraftAmbiguityAnswers,
) (requested []RequestedAnswer, answers map[string]string, err error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, ok, err := c.cards.load(p.ChangeID)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return nil, nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	latest := record.latest().card
	if latest.RequestRevision != p.RequestRevision {
		return nil, nil, genhighbay.MakeConflict(errors.New(
			"The plan changed since you chose these answers. Review the updated plan and choose again.",
		))
	}
	if len(p.Answers) == 0 {
		return nil, nil, genhighbay.MakeUnprocessable(errors.New("choose at least one answer"))
	}
	for id := range p.Answers {
		if questionByID(latest.Ambiguities, id) == nil {
			return nil, nil, genhighbay.MakeUnprocessable(fmt.Errorf("%q is not a question of this plan; reload the page and choose again", id))
		}
	}
	answers = make(map[string]string, len(p.Answers))
	for _, q := range latest.Ambiguities {
		sent, ok := p.Answers[q.ID]
		if !ok {
			continue
		}
		answer := normalizedAnswer(q, sent)
		answers[q.ID] = answer
		requested = append(requested, RequestedAnswer{
			QuestionID: q.ID, Question: q.Question, Answer: answer, Option: slices.Contains(q.Options, answer),
			Implemented: acceptsAnswer(q, answer),
		})
	}
	return requested, answers, nil
}

// recordAnswers records answers, the answers of revise_answers request p as
// requestedAnswers returned them, once the request's message was posted, on
// the revision they were checked against. Each answer replaces the one
// recorded earlier for its question. On a confirmed revision an answer equal
// to the confirmed one is recorded only when it replaces a recorded answer,
// which is how the user takes back a change they asked for; otherwise the
// confirmed answer already says it.
//
// It is a conflict when another revision became the change's latest while the
// message was being posted: the answers were for a revision that is gone, and
// the user chooses again on the new one. A save that fails says that the
// message was sent, so the user knows to send the answers again.
func (c *ControlPlane) recordAnswers(
	p *genhighbay.DraftAmbiguityAnswers, answers map[string]string,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, ok, err := c.cards.load(p.ChangeID)
	if err != nil {
		return fmt.Errorf("your message was sent, but Highbay could not record your answers; send them again: %w", err)
	}
	latest := record.latest().card
	if !ok || latest.RequestRevision != p.RequestRevision {
		return genhighbay.MakeConflict(errors.New(
			"The plan changed while your answers were being sent. Review the updated plan and choose again.",
		))
	}
	prior := record.answers
	merged := make(map[string]string, len(answers))
	if prior != nil {
		maps.Copy(merged, prior.answers)
	}
	confirmed := record.proposed == nil && latest.Status == StatusConfirmed
	for id, answer := range answers {
		if _, recorded := merged[id]; !recorded && confirmed && latest.Answers[id] == answer {
			continue
		}
		merged[id] = answer
	}
	if len(merged) == 0 {
		return nil
	}
	next := &answerDraft{baseRevision: latest.RequestRevision, answers: merged}
	if prior != nil {
		next.removals = prior.removals
		next.keptExamples = maps.Clone(prior.keptExamples)
		next.exampleAccepts = prior.exampleAccepts
		next.keptPreserved = prior.keptPreserved
		next.preservedAccepts = prior.preservedAccepts
		for _, previous := range prior.earlier {
			if merged[previous.Question.ID] == "" {
				next.earlier = append(next.earlier, previous)
			}
		}
	}
	if next.equal(prior) {
		return nil
	}
	record.answers = next
	record.deferredProposalRevision = ""
	if err := c.cards.save(record); err != nil {
		return fmt.Errorf("your message was sent, but Highbay could not record your answers; send them again: %w", err)
	}
	return nil
}

// views splits the recorded answers by whether their revision, whose
// questions are given, already accepts them: accepted answers are what reads
// report as draft_answers, the others as pending_answers. Each map is nil
// when it would be empty, and both are nil for a nil draft.
func (d *answerDraft) views(
	questions []*genhighbay.AmbiguityQuestion,
) (accepted, pending map[string]string) {
	if d == nil {
		return nil, nil
	}
	for _, q := range questions {
		answer, ok := d.answers[q.ID]
		switch {
		case !ok:
		case acceptsAnswer(q, answer):
			if accepted == nil {
				accepted = map[string]string{}
			}
			accepted[q.ID] = answer
		default:
			if pending == nil {
				pending = map[string]string{}
			}
			pending[q.ID] = answer
		}
	}
	return accepted, pending
}

// equal reports whether d and other record the same answers for the same
// revision; two nil drafts are equal.
func (d *answerDraft) equal(other *answerDraft) bool {
	if d == nil || other == nil {
		return d == other
	}
	return d.baseRevision == other.baseRevision && maps.Equal(d.answers, other.answers) &&
		maps.Equal(d.keptExamples, other.keptExamples) && slices.Equal(d.exampleAccepts, other.exampleAccepts) &&
		slices.Equal(d.keptPreserved, other.keptPreserved) && slices.Equal(d.preservedAccepts, other.preservedAccepts)
}
