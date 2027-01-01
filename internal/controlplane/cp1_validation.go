package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// This file holds the Checkpoint 1 checks applied to the caller's analysis and
// to the operator's confirmation: ambiguity questions and examples are checked
// and given code-owned IDs, and answers and confirmed examples are checked
// before a Change Card is confirmed. It also holds the code-authored span
// summaries propose_change and revise_change record when a request fails.

type (
	// cp1FaultStage names the step at which a propose_change or revise_change
	// request failed for a reason other than its input, for the span summary
	// cp1SafeFaultSummary writes.
	cp1FaultStage uint8

	// agreementChecks holds the two Git checks for the exact proposal the owner selected.
	agreementChecks struct {
		programs     agreementPrograms
		dependencies agreementDependencyCheck
	}
)

const (
	// cp1FaultRevision indicates canonical revision hashing failed before saving.
	cp1FaultRevision cp1FaultStage = iota + 1
	// cp1FaultStorageRead indicates loading Change Card storage failed before saving.
	cp1FaultStorageRead
	// cp1FaultStorageSave indicates saving or syncing Change Card storage failed;
	// because directory sync can fail after atomic file rename, whether the new
	// card version was persisted is unconfirmed until get_change is checked.
	cp1FaultStorageSave
)

// ConfirmIntent records the owner's complete answers and example table for a
// Change Card that needs confirmation or is already confirmed, or adopts the
// revision proposed beside a confirmed card. The caller must be the card's
// owner and name a revision the change holds, so an edit based on an older
// revision fails. Every open ambiguity must have an allowed answer.
//
// Naming the proposal's request_revision adopts it: the proposal, with these
// answers and examples, becomes the confirmed revision in force under a new
// request_revision with no approval, and the proposal slot is empty. While a
// proposal waits, naming the confirmed revision is refused: the user adopts
// or declines the proposal first. Otherwise, when a confirmed card's answers
// and examples are unchanged, the card is returned as it is; when they
// changed, the card is confirmed under a new request_revision, so previews
// and verification reports bound to the earlier revision no longer match it.
// The prompt, summary and preserved behaviors never change here: a new
// requirement on an existing card uses revise_change.
//
// An unchanged submission returns the saved card the same way get_change
// does: with its approval in Approval only while its suite_commit is still the
// tests' commit chosen for this revision and its binary digests still match
// the promotion target's current binaries, or in UnverifiedApproval when
// current binaries cannot be verified.
func (c *ControlPlane) ConfirmIntent(ctx context.Context, p *genhighbay.ConfirmIntentPayload) (*genhighbay.ChangeCard, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if p == nil || strings.TrimSpace(p.ChangeID) == "" || strings.TrimSpace(p.RequestRevision) == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("change_id and request_revision are required"))
	}
	c.initGate.RLock()
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	checks, err := c.readAgreementChecks(ctx, principal.ID, p.ChangeID, p.RequestRevision, wsDir)
	if err != nil {
		c.initGate.RUnlock()
		return nil, err
	}
	record, changed, err := c.confirm(ctx, principal, p, checks, wsDir, wsDev, wsIno)
	c.initGate.RUnlock()
	if err != nil {
		return nil, err
	}
	if changed {
		return record.card, nil
	}
	// The saved card is checked against the promotion target after c.mu is
	// released, because the target may be slow.
	return c.changeResult(ctx, record)
}

// proposedCardContent turns a proposal's analysis into Change Card content.
// It numbers the ambiguities <changeID>-ambiguity-NN and the examples check_NN
// in list order and returns the preserved behaviors as a new non-nil slice, so
// a card without any hashes them as an empty list. Non-Studio proposals
// (studioDesign == false) require at least one card-level example; Studio
// proposals carry concrete examples and open Decisions on evaluated Story Flows
// and must send an empty ambiguities list (and may send [] for examples).
func proposedCardContent(
	changeID string,
	in *genhighbay.CP1Analysis,
	studioDesign bool,
) ([]*genhighbay.AmbiguityQuestion, []*genhighbay.AcceptanceExample, []string, error) {
	if !studioDesign && len(in.Examples) == 0 {
		return nil, nil, nil, errors.New("examples: at least one example is required")
	}
	if studioDesign && len(in.Ambiguities) > 0 {
		return nil, nil, nil, errors.New("ambiguities: in a system design, define open choices as Story Decisions and send an empty list")
	}
	ambiguities, err := validateAmbiguities(changeID, in.Ambiguities)
	if err != nil {
		return nil, nil, nil, err
	}
	examples := make([]*genhighbay.AcceptanceExample, 0, len(in.Examples))
	for i, item := range in.Examples {
		examples = append(examples, &genhighbay.AcceptanceExample{
			ID:               fmt.Sprintf("check_%02d", i+1),
			Scenario:         item.Scenario,
			InputSummary:     item.InputSummary,
			ExpectedOutcome:  item.ExpectedOutcome,
			VerificationKind: item.VerificationKind,
		})
	}
	return ambiguities, examples, append(make([]string, 0, len(in.PreservedBehaviors)), in.PreservedBehaviors...), nil
}

// revisedCardContent turns a revision's analysis into Change Card content
// against prior, the card revision being revised. It requires every prior
// example ID to appear exactly once, either as an examples[].prior_id or in
// removed_example_ids, and every ID named there to be a prior example. Kept
// or edited examples keep their prior IDs; each new example gets the lowest
// check_NN ID absent from both the prior and the resulting tables. Non-Studio
// revisions (studioDesign == false) require at least one card-level example;
// Studio revisions carry open Decisions on evaluated Story Flows. They keep
// no Change Card questions and may send [] for examples while accounting for
// any retired prior card examples in removed_example_ids. Question edits
// retain the saved identity and order. The error names the first broken rule.
func revisedCardContent(
	prior, inForce *genhighbay.ChangeCard,
	draft *answerDraft,
	in *genhighbay.CP1RevisionAnalysis,
	studioDesign bool,
) ([]*genhighbay.AmbiguityQuestion, []*genhighbay.AcceptanceExample, []string, error) {
	if !studioDesign && len(in.Examples) == 0 {
		return nil, nil, nil, errors.New("examples: at least one example is required")
	}
	priorExamples := prior.Examples
	ambiguities, err := reviseAmbiguities(prior, inForce, draft, in.QuestionEdits)
	if err != nil {
		return nil, nil, nil, err
	}
	if studioDesign && len(ambiguities) > 0 {
		return nil, nil, nil, errors.New("question_edits: in a system design, define open choices as Story Decisions and remove the Change Card questions")
	}

	priorMap := make(map[string]bool, len(priorExamples))
	orderedPriorIDs := make([]string, 0, len(priorExamples))
	for _, ex := range priorExamples {
		if ex == nil || strings.TrimSpace(ex.ID) == "" {
			continue
		}
		priorMap[ex.ID] = true
		orderedPriorIDs = append(orderedPriorIDs, ex.ID)
	}

	seenRemoved := make(map[string]bool, len(in.RemovedExampleIds))
	for idx, remID := range in.RemovedExampleIds {
		if !priorMap[remID] {
			return nil, nil, nil, fmt.Errorf("removed_example_ids[%d] references unknown prior example ID %q", idx, remID)
		}
		if seenRemoved[remID] {
			return nil, nil, nil, fmt.Errorf("duplicate ID %q in removed_example_ids", remID)
		}
		seenRemoved[remID] = true
	}

	seenPrior := make(map[string]bool, len(in.Examples))
	for i, item := range in.Examples {
		if item.PriorID == nil {
			continue
		}
		priorID := *item.PriorID
		if !priorMap[priorID] {
			return nil, nil, nil, fmt.Errorf("examples[%d].prior_id references unknown prior example ID %q", i, priorID)
		}
		if seenPrior[priorID] {
			return nil, nil, nil, fmt.Errorf("duplicate prior_id %q at examples[%d]", priorID, i)
		}
		if seenRemoved[priorID] {
			return nil, nil, nil, fmt.Errorf("prior example ID %q appears in both examples[%d].prior_id and removed_example_ids", priorID, i)
		}
		seenPrior[priorID] = true
	}

	for _, pID := range orderedPriorIDs {
		if !seenPrior[pID] && !seenRemoved[pID] {
			return nil, nil, nil, fmt.Errorf("prior example ID %q is omitted from both examples and removed_example_ids", pID)
		}
	}

	// Reserve both exact and trimmed forms of every prior example ID so
	// newly allocated check_NN IDs never collide under confirm_intent's
	// validateConfirmedExamples check.
	reserved := make(map[string]bool, len(priorMap)*2+len(in.Examples))
	for id := range priorMap {
		reserved[id] = true
		reserved[strings.TrimSpace(id)] = true
	}

	examples := make([]*genhighbay.AcceptanceExample, 0, len(in.Examples))
	for _, item := range in.Examples {
		var id string
		if item.PriorID != nil {
			id = *item.PriorID
		} else {
			id = allocateExampleID(reserved)
		}
		examples = append(examples, &genhighbay.AcceptanceExample{
			ID:               id,
			Scenario:         item.Scenario,
			InputSummary:     item.InputSummary,
			ExpectedOutcome:  item.ExpectedOutcome,
			VerificationKind: item.VerificationKind,
		})
	}
	return ambiguities, examples, append(make([]string, 0, len(in.PreservedBehaviors)), in.PreservedBehaviors...), nil
}

// allocateExampleID finds the lowest unused fmt.Sprintf("check_%02d", n) (n >= 1)
// that is absent from reserved, marks it reserved, and returns it.
func allocateExampleID(reserved map[string]bool) string {
	for n := 1; ; n++ {
		candidate := fmt.Sprintf("check_%02d", n)
		if !reserved[candidate] {
			reserved[candidate] = true
			return candidate
		}
	}
}

// validateAmbiguities checks the questions on a first proposal and assigns
// their IDs in list order. A card without questions keeps its nil list.
func validateAmbiguities(
	changeID string, in []*genhighbay.CP1AnalysisAmbiguity,
) ([]*genhighbay.AmbiguityQuestion, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]*genhighbay.AmbiguityQuestion, 0, len(in))
	for i, q := range in {
		id := fmt.Sprintf("%s-ambiguity-%02d", changeID, i+1)
		question, err := ambiguityQuestion(id, "ambiguities", i, q.Question, q.Options, q.DraftOption, q.Explanation)
		if err != nil {
			return nil, err
		}
		out = append(out, question)
	}
	return out, nil
}

// reviseAmbiguities applies edits to the questions on prior in their saved
// order. Additions reserve the IDs of the current questions and of the
// revision still in force, including earlier draft answers awaiting review.
// Each existing ID may be changed once.
func reviseAmbiguities(
	prior, inForce *genhighbay.ChangeCard, draft *answerDraft, edits []*genhighbay.AmbiguityEdit,
) ([]*genhighbay.AmbiguityQuestion, error) {
	if len(edits) == 0 {
		return prior.Ambiguities, nil
	}
	questions := slices.Clone(prior.Ambiguities)
	current := make(map[string]int, len(questions))
	reserved := make(map[string]bool, len(questions)+len(inForce.Ambiguities))
	for i, q := range questions {
		current[q.ID], reserved[q.ID] = i, true
	}
	for _, q := range inForce.Ambiguities {
		reserved[q.ID] = true
	}
	if draft != nil {
		for _, answer := range draft.earlier {
			reserved[answer.Question.ID] = true
		}
	}
	changed := make(map[string]bool, len(edits))
	nextID := 1
	for i, entry := range edits {
		if add, ok := entry.Edit.AsAdd(); ok {
			var id string
			for {
				id = fmt.Sprintf("%s-ambiguity-%02d", prior.ChangeID, nextID)
				nextID++
				if !reserved[id] {
					break
				}
			}
			q, err := ambiguityQuestion(id, "question_edits", i, add.Question, add.Options, add.DraftOption, add.Explanation)
			if err != nil {
				return nil, err
			}
			questions = append(questions, q)
			continue
		}
		revision, revising := entry.Edit.AsRevise()
		carry, carrying := entry.Edit.AsCarry()
		var id string
		switch {
		case revising:
			id = revision.QuestionID
		case carrying:
			id = carry.QuestionID
		default:
			removal, _ := entry.Edit.AsRemove()
			id = removal.QuestionID
		}
		index, known := current[id]
		if !known && !carrying {
			return nil, fmt.Errorf("question_edits[%d] references unknown question %q", i, id)
		}
		if changed[id] {
			return nil, fmt.Errorf("question_edits[%d] repeats question %q", i, id)
		}
		changed[id] = true
		if !known {
			// A carry can resolve a review of a question already removed.
			continue
		}
		if !revising {
			questions[index] = nil
			continue
		}
		q, err := ambiguityQuestion(id, "question_edits", i,
			revision.Question, revision.Options, revision.DraftOption, revision.Explanation)
		if err != nil {
			return nil, err
		}
		questions[index] = q
	}
	questions = slices.DeleteFunc(questions, func(q *genhighbay.AmbiguityQuestion) bool { return q == nil })
	if len(questions) == 0 {
		return nil, nil
	}
	return questions, nil
}

// ambiguityQuestion refuses duplicate options and a draft option that differs
// from its listed option, so accepting the draft uses the person's exact words.
func ambiguityQuestion(
	id, field string, index int, question string, options []string, draftOption, explanation *string,
) (*genhighbay.AmbiguityQuestion, error) {
	seen := make(map[string]bool, len(options))
	for i, option := range options {
		trimmed := strings.TrimSpace(option)
		if seen[trimmed] {
			return nil, fmt.Errorf("ambiguity %q (%s[%d]) has duplicate option at options[%d]", id, field, index, i)
		}
		seen[trimmed] = true
	}
	if draftOption != nil && !slices.Contains(options, *draftOption) {
		return nil, fmt.Errorf("ambiguity %q (%s[%d]) has draft_option %q, which is not one of its options: %q",
			id, field, index, *draftOption, options)
	}
	return &genhighbay.AmbiguityQuestion{
		ID: id, Question: question, Options: options, DraftOption: draftOption, Explanation: explanation,
	}, nil
}

// validateAmbiguityAnswers verifies that answers resolves every open ambiguity
// question with exactly one of its declared options and names no other
// question. It reports every problem in one error, so a caller fixes all of
// them in one retry: missing answers and answers that are not an option, in
// question order and each with its options quoted, then answers that are an
// option other than the question's draft option, then answers for unknown
// question IDs in sorted order. When an answer is missing or is not an
// option, the error points to revise_change for a decision that none of the
// options expresses; when an answer is not what the draft implements, it
// points to revise_change so the draft implements it before confirmation.
func validateAmbiguityAnswers(questions []*genhighbay.AmbiguityQuestion, answers map[string]string) error {
	known := make(map[string]bool, len(questions))
	var problems []string
	for _, q := range questions {
		known[q.ID] = true
		ans, has := answers[q.ID]
		switch {
		case !has || strings.TrimSpace(ans) == "":
			problems = append(problems, fmt.Sprintf("missing confirmation answer for ambiguity %q (options: %q)", q.ID, q.Options))
		case !slices.Contains(q.Options, ans):
			problems = append(problems, fmt.Sprintf("answer %q for ambiguity %q is not one of its options: %q", ans, q.ID, q.Options))
		}
	}
	unresolved := len(problems) > 0
	// An option other than the draft's is a valid answer the draft does not
	// implement yet: confirming it would agree a design, examples and
	// preserved behaviors that say something else.
	var undrafted []string
	for _, q := range questions {
		if ans, has := answers[q.ID]; has && q.DraftOption != nil && slices.Contains(q.Options, ans) && ans != *q.DraftOption {
			undrafted = append(undrafted, fmt.Sprintf("answer %q for ambiguity %q is not what the draft implements (%q)", ans, q.ID, *q.DraftOption))
		}
	}
	problems = append(problems, undrafted...)
	var unknown []string
	for id := range answers {
		if !known[id] {
			unknown = append(unknown, id)
		}
	}
	slices.Sort(unknown)
	for _, id := range unknown {
		problems = append(problems, fmt.Sprintf("unexpected confirmation answer for unknown ambiguity %q", id))
	}
	if len(problems) == 0 {
		return nil
	}
	msg := strings.Join(problems, "; ")
	if unresolved {
		msg += "; each answer must be exactly one of its question's options; for a decision that no option expresses, ask your coding agent to revise the change"
	}
	if len(undrafted) > 0 {
		msg += "; ask your coding agent to revise the change for each such answer, so the design, Story, examples and preserved behaviors implement it, then confirm the revised change"
	}
	return errors.New(msg)
}

// validateConfirmedExamples validates that every confirmed AcceptanceExample has a
// unique non-empty ID and valid fields. Studio revisions (allowEmpty == true)
// may confirm an empty card example table because concrete examples live on
// evaluated Story Flows; non-Studio revisions require at least one example.
func validateConfirmedExamples(in []*genhighbay.AcceptanceExample, allowEmpty bool) ([]*genhighbay.AcceptanceExample, error) {
	if in == nil {
		return nil, errors.New("examples is required")
	}
	if !allowEmpty && len(in) == 0 {
		return nil, errors.New("at least one example is required")
	}
	seenIDs := make(map[string]bool, len(in)*2)
	out := make([]*genhighbay.AcceptanceExample, 0, len(in))
	for i, item := range in {
		if item == nil {
			return nil, fmt.Errorf("examples[%d] is nil", i)
		}
		trimmedID := strings.TrimSpace(item.ID)
		if trimmedID == "" ||
			strings.TrimSpace(item.Scenario) == "" ||
			strings.TrimSpace(item.InputSummary) == "" ||
			strings.TrimSpace(item.ExpectedOutcome) == "" {
			return nil, fmt.Errorf("examples[%d] requires non-empty id, scenario, input_summary, and expected_outcome", i)
		}
		if item.VerificationKind != "deterministic" && item.VerificationKind != "model_judged" {
			return nil, fmt.Errorf("examples[%d] has invalid verification_kind %q", i, item.VerificationKind)
		}
		if seenIDs[item.ID] || seenIDs[trimmedID] {
			return nil, fmt.Errorf("duplicate example id %q", item.ID)
		}
		seenIDs[item.ID] = true
		seenIDs[trimmedID] = true
		out = append(out, &genhighbay.AcceptanceExample{
			ID:               item.ID,
			Scenario:         item.Scenario,
			InputSummary:     item.InputSummary,
			ExpectedOutcome:  item.ExpectedOutcome,
			VerificationKind: item.VerificationKind,
		})
	}
	return out, nil
}

// cp1RejectedAnalysisSummary returns the code-authored span summary for a
// propose_change (revise false) or revise_change (revise true) request whose
// analysis broke a rule that spans fields. It never repeats the caller's text;
// the request's error message names the rule.
func cp1RejectedAnalysisSummary(revise bool) string {
	if revise {
		return "Change Card analysis broke a revision rule (this request did not modify the Change Card); correct the analysis and retry revise_change."
	}
	return "Change Card analysis broke a proposal rule (this request did not save a Change Card); correct the analysis and retry propose_change."
}

// cp1SafeFaultSummary returns a strictly code-authored, request-scoped
// diagnostic summary for a propose_change or revise_change fault span.
// Because MCP masks internal server faults from tool callers, each summary
// states truthfully whether this request's write ran or remained unconfirmed
// and names the concrete operator or retry action without exposing prompts,
// analysis text, credentials, or host paths.
func cp1SafeFaultSummary(revise bool, stage cp1FaultStage) string {
	outcome := "this request did not save a Change Card"
	op := "CP1 proposal"
	if revise {
		outcome = "this request did not modify the Change Card"
		op = "CP1 revision"
	}
	switch stage {
	case cp1FaultRevision:
		return fmt.Sprintf("%s failed while encoding the card revision (%s); ask the server operator to check server diagnostics.", op, outcome)
	case cp1FaultStorageRead:
		return fmt.Sprintf("%s could not read Change Card storage (%s); preserve your request and ask the server operator to check private card storage.", op, outcome)
	case cp1FaultStorageSave:
		if revise {
			return "CP1 revision could not confirm Change Card save; preserve your request, call get_change to check the saved card revision, and ask the server operator to check private card storage before retrying."
		}
		return "CP1 proposal could not confirm Change Card save; preserve your request, call get_change to check whether the card was saved, and ask the server operator to check private card storage before retrying."
	default:
		panic(fmt.Sprintf("unknown cp1FaultStage %d", stage))
	}
}

// readAgreementChecks captures the selected proposal while holding the card
// lock, then compares its immutable Git inputs without holding that lock.
func (c *ControlPlane) readAgreementChecks(
	ctx context.Context, owner, changeID, requestRevision, workspace string,
) (agreementChecks, error) {
	c.mu.RLock()
	record, err := c.ownedCardWorkflow(owner, changeID)
	if err != nil {
		c.mu.RUnlock()
		return agreementChecks{}, err
	}
	selected, err := studioRevisionAt(&record, &requestRevision)
	if err != nil || !selected.isLatest || selected.subjectKind != "proposal" {
		c.mu.RUnlock()
		return agreementChecks{}, nil
	}
	revision := selected.revision
	workflow, err := record.revisionWorkflow(revision)
	if err != nil {
		c.mu.RUnlock()
		return agreementChecks{}, err
	}
	programs, err := c.bindAgreementPrograms(owner, revision, workflow)
	c.mu.RUnlock()
	if err != nil {
		return agreementChecks{}, err
	}
	programs, err = c.checkAgreementPrograms(ctx, programs, revision)
	if err != nil {
		return agreementChecks{}, err
	}
	checks := agreementChecks{programs: programs}
	if revision.reviewsDependencies() {
		checks.dependencies = c.checkAgreementDependencies(ctx, workspace, revision, record.designCommit)
	}
	return checks, nil
}

// confirm saves the exact agreement while holding the Change Card lock.
// checked holds the Git results, which apply only to the same saved inputs.
func (c *ControlPlane) confirm(
	ctx context.Context,
	principal Principal,
	p *genhighbay.ConfirmIntentPayload,
	checked agreementChecks,
	wsDir string,
	wsDev, wsIno uint64,
) (storedChangeCard, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, ok, err := c.cards.load(p.ChangeID)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	if !ok {
		return storedChangeCard{}, false, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return storedChangeCard{}, false, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	// base is the revision these answers and examples confirm: the proposal
	// when the request adopts it, otherwise the revision in force.
	base := record.revisionInForce()
	adopting := record.proposed != nil && record.proposed.card.RequestRevision == p.RequestRevision
	switch {
	case adopting:
		base = *record.proposed
	case record.proposed != nil && record.agreedRevision() == p.RequestRevision:
		return storedChangeCard{}, false, genhighbay.MakeConflict(fmt.Errorf(
			"change_id %q has a proposed revision %q waiting; Adopt it (confirm it with its request_revision) or Decline it (decline_revision) before refining the confirmed revision",
			p.ChangeID,
			record.proposed.card.RequestRevision,
		))
	case record.card.RequestRevision != p.RequestRevision:
		return storedChangeCard{}, false, genhighbay.MakeConflict(fmt.Errorf("request_revision mismatch for %q: got %q, want %q", p.ChangeID, p.RequestRevision, record.latest().card.RequestRevision))
	}
	existing := base.card
	architectureBlocker, err := c.architectureAgreementBlocker(ctx, record)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	if architectureBlocker != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(architectureBlocker.Message))
	}
	if blocker := record.designUpdateAgreementBlocker(); blocker != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(blocker.Message))
	}
	if blocker := record.agreedObligationBlocker(); blocker != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(blocker.Message))
	}
	workflow, err := record.revisionWorkflow(base)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	base.evaluation.workflow = workflow
	if adopting || record.card.Status != StatusConfirmed {
		programs, err := c.bindAgreementPrograms(record.owner, base, workflow)
		if err != nil {
			return storedChangeCard{}, false, err
		}
		if err := checked.programs.admit(programs); err != nil {
			return storedChangeCard{}, false, err
		}
	}
	baseline, err := c.studioAgreementBaseline(ctx, record, base, adopting)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	serviceChanges, err := c.agreementServiceChanges(ctx, &baseline, base, workflow)
	if err != nil {
		return storedChangeCard{}, false, err
	}

	var opState string
	var opDiag *genhighbay.StudioDesignDiagnostic
	if adopting || record.card.Status != StatusConfirmed {
		opState, opDiag = c.activeProposalOpStateLocked(principal.ID, p.ChangeID, wsDir, wsDev, wsIno)
	}
	decisions, err := c.assessWorkflowDecisions(record, base, workflow)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	predecessorsReviewed := slices.EqualFunc(
		decisions.predecessors, p.ReviewedPredecessors,
		func(saved changeRevision, reviewed *genhighbay.ChangeRevision) bool {
			return reviewed != nil && saved.ChangeID == reviewed.ChangeID &&
				saved.RequestRevision == reviewed.RequestRevision
		},
	)
	if decisions.predecessorChanged || !predecessorsReviewed {
		return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
			"An earlier request changed after you opened this proposal. Review what changed before agreeing.",
		))
	}
	if p.WaiveReviewID != nil && !p.WaiveSkeptic {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(
			"waive_review_id requires an explicit waiver. Choose Agree without the Skeptic’s review or omit the review ID.",
		))
	}
	forAgreement := base
	forAgreement.skepticFindings = record.skepticFindingsOnRevision(base, base.skepticFindings)
	if p.KeepArchitecture != nil {
		if !base.architectureReview.offersKeep() || base.architectureReview.Kept || base.card.Status == StatusConfirmed {
			return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(
				"this proposal does not offer a choice to keep its architecture with the feature",
			))
		}
		brief, found, err := c.cards.loadBrief(p.ChangeID)
		if err != nil {
			return storedChangeCard{}, false, err
		}
		if !found || brief.Delivery == nil || brief.Delivery.DesignTarget == nil ||
			!c.sameAdoptionTarget(base.architectureReview.Target, *brief.Delivery.DesignTarget) {
			return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
				"the proposal's committed repository changed. Reopen the proposal before agreeing",
			))
		}
		if base.architectureReview.Target.Directory != wsDir {
			return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
				"the proposal's checked project folder is unavailable. Return to that folder before agreeing",
			))
		}
		root, err := openSavedAdoptionRoot(base.architectureReview.Target)
		if err != nil {
			return storedChangeCard{}, false, genhighbay.MakeConflict(fmt.Errorf(
				"the proposal's checked project folder is unavailable: %w", err,
			))
		}
		_, _, head, checkoutErr := currentProjectCommit(ctx, base.architectureReview.Target.Directory)
		if err := errors.Join(checkoutErr, root.Close()); err != nil {
			return storedChangeCard{}, false, err
		}
		if head != string(base.architectureReview.Target.Commit) {
			return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
				"the proposal's committed repository changed. Reopen the proposal before agreeing",
			))
		}
		if _, err := c.cards.proposalImportIssues(base.architectureReview.Inherited); err != nil {
			return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(
				"Highbay could not read the proposal's saved import findings. Ask the Architect to check the design again",
			))
		}
		kept := *base.architectureReview
		kept.Kept = true
		base.architectureReview, forAgreement.architectureReview = &kept, &kept
	}
	effectiveSkepticStatus, err := validateStudioAgreementGate(
		forAgreement, workflow, decisions, baseline, serviceChanges, opState, opDiag, p.WaiveSkeptic,
	)
	if err != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(err)
	}
	if p.WaiveSkeptic && (p.WaiveReviewID == nil || string(*p.WaiveReviewID) != base.skepticPass.ReviewID) {
		return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
			"the requested waiver does not match the proposal's current review. Reopen the proposal before agreeing without the Skeptic’s review.",
		))
	}
	if existing.Status == StatusNeedsConfirmation && base.reviewsDependencies() {
		review, keepsPrior, err := checked.dependencies.admit(base, record.designCommit, baseline.recoversDroppedAgreement)
		if err != nil {
			return storedChangeCard{}, false, err
		}
		base.dependencyReview = review
		baseline.recoversDroppedAgreement = keepsPrior
	}
	// A proposal can still have this revision after another tab records an
	// answer. Agree may supply an answer only where none was recorded.
	if existing.Status != StatusConfirmed && record.answers != nil {
		for id, saved := range record.answers.answers {
			if p.Answers[id] != saved {
				return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
					"An answer in this proposal changed after you opened it. This proposal wasn’t agreed—review the updated answers before agreeing.",
				))
			}
		}
	}
	if err := validateAmbiguityAnswers(existing.Ambiguities, p.Answers); err != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(err)
	}
	examples, err := validateConfirmedExamples(p.Examples, workflow != nil)
	if err != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(fmt.Errorf("invalid confirmed examples: %w", err))
	}
	if workflow != nil && !slices.EqualFunc(examples, existing.Examples, sameExample) {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(
			"the submitted examples differ from the saved Studio design. Request a design change so the Architect can save the examples in a revision for review, then agree to that revision.",
		))
	}
	// Without an evaluated design, changed answers or examples produce a new
	// revision. An agreed Studio design keeps its ID even when an earlier
	// request's choices have since changed, so only a new proposal replaces it.
	confirmedBy := principal.ID
	confirmed := &genhighbay.ChangeCard{
		EarlierAnswerReviews:    []*genhighbay.EarlierAnswerReview{},
		EarlierExampleReviews:   []*genhighbay.EarlierExampleReview{},
		EarlierPreservedReviews: []*genhighbay.EarlierPreservedReview{},
		QuestionCarries:         nonNilSlice(existing.QuestionCarries),
		ChangeID:                existing.ChangeID,
		Status:                  StatusConfirmed,
		Prompt:                  existing.Prompt,
		RevisionNote:            existing.RevisionNote,
		Summary:                 existing.Summary,
		Ambiguities:             existing.Ambiguities,
		Answers:                 maps.Clone(p.Answers),
		Examples:                examples,
		PreservedBehaviors:      slices.Clone(existing.PreservedBehaviors),
		BasedOn:                 revisionReferences(decisions.predecessors),
		Stories:                 storySummaryItemsOrNil(base.stories),
		ConfirmedBy:             &confirmedBy,
	}
	if effectiveSkepticStatus != "" {
		s := effectiveSkepticStatus
		confirmed.SkepticStatus = &s
	}
	if len(base.skepticFindings) > 0 || effectiveSkepticStatus != "" {
		confirmed.SkepticFindings = cloneSkepticFindings(base.skepticFindings)
		if confirmed.SkepticFindings == nil {
			confirmed.SkepticFindings = []*genhighbay.SkepticFinding{}
		}
	}
	confirmedChoices, finalizedChoices := agreementDecisionAnswers(base, workflow, decisions)
	// A new agreement saves only what the person was shown. An agreement already
	// in force has its choices, and agreeing to it again authorizes nothing new.
	if existing.Status != StatusConfirmed &&
		!newAgreementTerms(workflow, decisions, confirmedChoices).reviewed(p.ReviewedChoices, p.ReviewedRemovals) {
		return storedChangeCard{}, false, genhighbay.MakeConflict(errors.New(
			"The choices in this proposal changed after you opened it. This proposal wasn’t agreed—review the updated choices before agreeing.",
		))
	}
	decisionChanges := record.agreementDecisionChanges(base.draftSeq, decisions, confirmedChoices)
	rev := existing.RequestRevision
	if workflow == nil || existing.Status != StatusConfirmed {
		rev, err = record.confirmedRevisionIdentity(
			confirmed, &base, confirmedChoices, decisionChanges, baseline.recoversDroppedAgreement,
		)
		if err != nil {
			return storedChangeCard{}, false, err
		}
	}
	for _, choice := range confirmedChoices {
		if _, finalized := finalizedChoices[choice.DecisionKey]; finalized {
			choice.VerifiedAtRevision = &rev
		}
	}
	// The review names the proposal the person saw. The build names the
	// confirmed revision, whose content is hashed separately.
	var earlyAgreementReview savedEarlyAgreementReview
	if rev == record.agreedRevision() {
		earlyAgreementReview = record.earlyAgreementReview
	}
	if effectiveSkepticStatus == skepticStatusWaivedWhileRunning && base.skepticStatus != skepticStatusWaivedWhileRunning {
		earlyAgreementReview, err = c.cards.waiveSkepticReview(base, baseline, rev)
		if err != nil {
			return storedChangeCard{}, false, err
		}
	}
	confirmed.EarlyAgreementReview = earlyAgreementReviewItem(earlyAgreementReview)
	if rev == existing.RequestRevision && !adopting {
		// Same answers and examples on an already confirmed card. Agreeing
		// to it again takes back a change to an answer the user had asked
		// for and not yet received.
		needSave := record.answers != nil ||
			earlyAgreementReview.ProposalRevision != record.earlyAgreementReview.ProposalRevision
		record.answers = nil
		record.earlyAgreementReview = earlyAgreementReview
		if effectiveSkepticStatus != "" && record.skepticStatus != effectiveSkepticStatus {
			record.skepticStatus = effectiveSkepticStatus
			s := effectiveSkepticStatus
			record.card.SkepticStatus = &s
			needSave = true
		}
		if needSave {
			if err := c.cards.save(record); err != nil {
				return storedChangeCard{}, false, err
			}
		}
		return record, false, nil
	}
	confirmed.RequestRevision = rev
	var layoutJSON string
	if rev == record.agreedRevision() {
		layoutJSON = record.agreedLayoutJSON
	} else if base.systemEval != nil && base.systemEval.ModelJSON != "" {
		var workspaceLayout map[string]json.RawMessage
		if c.initPhase.Load() == nil {
			repo, prefix, commit, err := currentProjectCommit(ctx, wsDir)
			if err != nil {
				return storedChangeCard{}, false, err
			}
			workspaceLayout, _, err = readProjectDiagramLayout(ctx, wsDir, wsDev, wsIno, repo, prefix, commit)
			if err != nil {
				return storedChangeCard{}, false, err
			}
		}
		layoutJSON, err = marshalMergedLayout(workspaceLayout, record.diagramLayouts)
		if err != nil {
			return storedChangeCard{}, false, err
		}
	}
	revTargets := cloneRevisionTargets(record.revisionTargets)
	// A report on this agreement may arrive after a new proposal has
	// started. Keep the targets admitted for the design under both identities.
	if base.systemEval != nil && base.reviewableForSkeptic() {
		if revTargets == nil {
			revTargets = make(map[string]map[string]string, 1)
		}
		revTargets[rev] = allTargetFingerprints(base.systemEval)
	}
	var revOrder []string
	if base.systemEval != nil || len(record.revisionOrder) > 0 {
		revOrder = recordRevisionOrder(record.revisionOrder, rev)
	}
	if err := record.settleDecisions(); err != nil {
		return storedChangeCard{}, false, err
	}
	agreed := base
	agreed.card = confirmed
	agreed.skepticStatus = effectiveSkepticStatus
	agreed.skepticFindings = cloneSkepticFindings(base.skepticFindings)
	agreed.decisionAnswers = confirmedChoices
	agreed.decisionChanges = decisionChanges
	agreed.agreedLayoutJSON = layoutJSON
	// Agreeing empties the proposal slot and ends what belonged to it. Promotion
	// follows verification.
	saved := record
	saved.setRevisionInForce(agreed)
	saved.earlyAgreementReview = earlyAgreementReview
	saved.revisionTargets = revTargets
	saved.revisionOrder = revOrder
	saved.proposed = nil
	saved.answers = nil
	saved.deferredProposalRevision = ""
	saved.deferredSkepticFindings = nil
	priorAgreement := record.revisionInForce()
	prior := record.earlyAgreementReview
	if prior.ProposalRevision != "" && (prior.ReviewID != earlyAgreementReview.ReviewID || rev != record.agreedRevision()) {
		// Startup can leave an older waiver unbound if saving its identity failed.
		prior = record.identifiedActiveWaiver()
		if saved.waivedReviewHistory == nil {
			saved.waivedReviewHistory = make(map[string]savedEarlyAgreementReview)
		}
		saved.waivedReviewHistory[prior.ReviewID] = prior
	}
	saved.rememberDesign(priorAgreement)
	if adopting {
		saved.rememberDesign(*record.proposed)
	}
	saved.recordProposalOutcome(proposalAgreed)
	if err := c.cards.save(saved); err != nil {
		return storedChangeCard{}, false, err
	}
	return saved, true, nil
}

// agreementDecisionAnswers prepares the exact choices the owner is agreeing
// to. Carried answers and finalized exploratory choices gain authorization
// here. The caller sets those choices' final evidence revision once it knows
// the agreement's identity.
func agreementDecisionAnswers(
	base storedRevision, workflow *evaluationWorkflow, decisions revisionDecisionAssessment,
) ([]*genhighbay.DecisionAnswerState, map[string]struct{}) {
	confirmed := cloneDecisionAnswers(base.decisionAnswers)
	finalized := make(map[string]struct{})
	reviewed := base.card.RequestRevision
	authorize := func(key string, option *genhighbay.StudioDecisionOption) {
		confirmed = upsertDecisionAnswer(confirmed, &genhighbay.DecisionAnswerState{
			DecisionKey:        key,
			Answer:             option.Label,
			Commitment:         option.Commitment,
			SeenRevision:       reviewed,
			VerifiedAtRevision: &reviewed,
			Status:             decisionStatusConfirmed,
		})
		finalized[key] = struct{}{}
	}
	for _, carry := range base.card.QuestionCarries {
		if option := decisions.carried[carry.DecisionKey]; option != nil {
			authorize(carry.DecisionKey, option)
		}
	}
	if workflow != nil {
		for _, decision := range workflow.Decisions {
			if decision == nil || decisions.carried[decision.Key] != nil {
				continue
			}
			if option := decisions.appliedInDraft(decision); option != nil {
				authorize(decision.Key, option)
				continue
			}
			// An earlier draft or agreement of this change can hold the answer
			// the design still uses. Saving it here makes the agreement's ID
			// cover it. Earlier requests keep their own answers.
			standing := decisions.standing[decision.Key]
			previous, settled := standing.AsSettledInPredecessor()
			own := standing.Kind() == genhighbay.DecisionStandingKindRecordedHere ||
				settled && previous.Source.ChangeID == base.card.ChangeID
			if own && findRecordedDecisionAnswer(confirmed, decision.Key) == nil {
				answer := *decisions.answers[decision.Key]
				confirmed = upsertDecisionAnswer(confirmed, &answer)
			}
		}
	}
	return confirmed, finalized
}
