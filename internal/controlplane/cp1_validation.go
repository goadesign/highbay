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
	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	record, changed, err := c.confirm(ctx, principal, p, wsDir, wsDev, wsIno)
	if err != nil {
		return nil, err
	}
	c.wakeBuildQueue()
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
// (allowEmptyExamples == false) require at least one card-level example; Studio
// proposals carry concrete examples on evaluated Story Flows and may send [].
func proposedCardContent(
	changeID string,
	in *genhighbay.CP1Analysis,
	allowEmptyExamples bool,
) ([]*genhighbay.AmbiguityQuestion, []*genhighbay.AcceptanceExample, []string, error) {
	if !allowEmptyExamples && len(in.Examples) == 0 {
		return nil, nil, nil, errors.New("examples: at least one example is required")
	}
	ambiguities, err := validateAmbiguities(changeID, in.Ambiguities, nil)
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
// revisions (allowEmptyExamples == false) require at least one card-level
// example; Studio revisions may send [] while accounting for any retired prior
// card examples in removed_example_ids.
// Ambiguities are checked as for a proposal; a question whose text is
// unchanged keeps its prior ID (questionIDs). The preserved behaviors are
// returned as a new non-nil slice. The error names the first broken rule.
func revisedCardContent(
	changeID string,
	prior *genhighbay.ChangeCard,
	in *genhighbay.CP1RevisionAnalysis,
	allowEmptyExamples bool,
) ([]*genhighbay.AmbiguityQuestion, []*genhighbay.AcceptanceExample, []string, error) {
	if !allowEmptyExamples && len(in.Examples) == 0 {
		return nil, nil, nil, errors.New("examples: at least one example is required")
	}
	priorExamples := prior.Examples
	ambiguities, err := validateAmbiguities(changeID, in.Ambiguities, prior.Ambiguities)
	if err != nil {
		return nil, nil, nil, err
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

// validateAmbiguities gives each ambiguity question its code-owned ID
// (questionIDs, against the prior revision's questions, nil for a proposal)
// and rejects a question that repeats an option, comparing options both
// exactly and with surrounding whitespace removed. It returns nil when in is
// empty, so a card without ambiguities hashes them as null, as saved cards
// always have.
func validateAmbiguities(
	changeID string,
	in []*genhighbay.CP1AnalysisAmbiguity,
	prior []*genhighbay.AmbiguityQuestion,
) ([]*genhighbay.AmbiguityQuestion, error) {
	if len(in) == 0 {
		return nil, nil
	}
	ids := questionIDs(changeID, in, prior)
	out := make([]*genhighbay.AmbiguityQuestion, 0, len(in))
	for i, q := range in {
		id := ids[i]
		seenOpts := make(map[string]bool, len(q.Options)*2)
		opts := make([]string, 0, len(q.Options))
		for j, opt := range q.Options {
			trimmed := strings.TrimSpace(opt)
			if seenOpts[opt] || seenOpts[trimmed] {
				return nil, fmt.Errorf("ambiguity %q (ambiguities[%d]) has duplicate option at options[%d]", id, i, j)
			}
			seenOpts[opt] = true
			seenOpts[trimmed] = true
			opts = append(opts, opt)
		}
		// The draft option is one of the options exactly, never a trimmed or
		// reworded form: the page compares the user's answer with it.
		if q.DraftOption != nil && !slices.Contains(opts, *q.DraftOption) {
			return nil, fmt.Errorf("ambiguity %q (ambiguities[%d]) has draft_option %q, which is not one of its options: %q", id, i, *q.DraftOption, opts)
		}
		out = append(out, &genhighbay.AmbiguityQuestion{
			ID:          id,
			Question:    q.Question,
			Options:     opts,
			DraftOption: q.DraftOption,
			Explanation: q.Explanation,
		})
	}
	return out, nil
}

// questionIDs returns the code-owned ID of each question of in, in order. A
// question whose text, ignoring surrounding whitespace, is that of a question
// in prior keeps that question's ID, so answers recorded for it still name
// it; when several share one text they take the prior IDs in order, each at
// most once. Every other question gets the lowest <changeID>-ambiguity-NN
// that neither prior nor the result uses, which numbers a proposal's
// questions, with no prior, in list order.
func questionIDs(
	changeID string, in []*genhighbay.CP1AnalysisAmbiguity, prior []*genhighbay.AmbiguityQuestion,
) []string {
	used := make(map[string]bool, len(prior)+len(in))
	unclaimed := make(map[string][]string, len(prior))
	for _, q := range prior {
		used[q.ID] = true
		text := strings.TrimSpace(q.Question)
		unclaimed[text] = append(unclaimed[text], q.ID)
	}
	ids := make([]string, len(in))
	for i, q := range in {
		text := strings.TrimSpace(q.Question)
		if kept := unclaimed[text]; len(kept) > 0 {
			ids[i], unclaimed[text] = kept[0], kept[1:]
		}
	}
	next := 1
	for i := range ids {
		for ids[i] == "" {
			candidate := fmt.Sprintf("%s-ambiguity-%02d", changeID, next)
			next++
			if !used[candidate] {
				used[candidate] = true
				ids[i] = candidate
			}
		}
	}
	return ids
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

// confirm applies a confirm_intent submission and, under the same hold of
// c.mu, queues the agreed revision to build, so a later confirmation's pin
// can never be replaced by an earlier one's. When the queue cannot be saved,
// the confirmation is still saved and the error says so.
func (c *ControlPlane) confirm(
	ctx context.Context,
	principal Principal,
	p *genhighbay.ConfirmIntentPayload,
	wsDir string,
	wsDev, wsIno uint64,
) (storedChangeCard, bool, error) {
	saveChoices := c.prepareAgentChoices(ctx, p.BuildChoices)
	c.mu.Lock()
	defer c.mu.Unlock()
	record, changed, err := c.confirmLocked(ctx, principal, p, wsDir, wsDev, wsIno, saveChoices)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	if err := c.enqueueAgreed(record); err != nil {
		return storedChangeCard{}, false, fmt.Errorf(
			"your agreement was saved, but Highbay could not add the change to the build queue; reorder the queue to add it: %w", err,
		)
	}
	return record, changed, nil
}

// confirmLocked applies a confirm_intent submission; callers hold c.mu. It returns the
// saved change and true when the submission adopted the proposal or changed
// the answers or examples, or the unchanged saved change and false.
func (c *ControlPlane) confirmLocked(
	ctx context.Context,
	principal Principal,
	p *genhighbay.ConfirmIntentPayload,
	wsDir string,
	wsDev, wsIno uint64,
	saveChoices func() error,
) (storedChangeCard, bool, error) {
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
	if blocker := record.designUpdateAgreementBlocker(); blocker != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(errors.New(blocker.Message))
	}
	baseline, effectiveBaseAuthored, err := c.studioAgreementBaseline(ctx, record, base, adopting)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	var authored map[string]string
	if baseline.evaluation != nil {
		authored, err = c.cards.readAuthoredDesign(ctx, base.designCommit)
		if err != nil {
			return storedChangeCard{}, false, err
		}
	}

	var opState, opDiag string
	if adopting || record.card.Status != StatusConfirmed {
		opState, opDiag = c.activeProposalOpStateLocked(principal.ID, p.ChangeID, wsDir, wsDev, wsIno)
	}
	effectiveSkepticStatus, err := validateStudioAgreementGate(base, baseline.evaluation, effectiveBaseAuthored, authored, opState, opDiag, p.WaiveSkeptic)
	if err != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(err)
	}
	if err := validateAmbiguityAnswers(existing.Ambiguities, p.Answers); err != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(err)
	}
	examples, err := validateConfirmedExamples(p.Examples, base.systemEval != nil)
	if err != nil {
		return storedChangeCard{}, false, genhighbay.MakeUnprocessable(fmt.Errorf("invalid confirmed examples: %w", err))
	}
	// Changed answers or examples produce a new revision; an unchanged
	// submission returns existing below.
	confirmedBy := principal.ID
	confirmed := &genhighbay.ChangeCard{
		ChangeID:           existing.ChangeID,
		Status:             StatusConfirmed,
		Prompt:             existing.Prompt,
		RevisionNote:       existing.RevisionNote,
		Summary:            existing.Summary,
		Ambiguities:        existing.Ambiguities,
		Answers:            maps.Clone(p.Answers),
		Examples:           examples,
		PreservedBehaviors: slices.Clone(existing.PreservedBehaviors),
		Stories:            storySummaryItemsOrNil(base.stories),
		ConfirmedBy:        &confirmedBy,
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
	rev, err := computeCanonicalRevisionWithDeps(confirmed, record.owner, base.designCommit, base.designDeps)
	if err != nil {
		return storedChangeCard{}, false, err
	}
	if baseline.recoversDroppedAgreement && base.designCommit != record.designCommit {
		// The fresh evaluation supplies recovery provenance. An otherwise
		// identical agreement keeps the snapshot already pinned by its ID.
		prior, err := computeCanonicalRevisionWithDeps(confirmed, record.owner, record.designCommit, base.designDeps)
		if err != nil {
			return storedChangeCard{}, false, err
		}
		if prior == record.agreedRevision() {
			rev, base.designCommit = prior, record.designCommit
		}
	}
	// The review names the proposal the person saw. The build names the
	// confirmed revision, whose content is hashed separately.
	var earlyAgreementReview savedEarlyAgreementReview
	if rev == record.agreedRevision() {
		earlyAgreementReview = record.earlyAgreementReview
	}
	if effectiveSkepticStatus == skepticStatusWaivedWhileRunning && base.skepticStatus != skepticStatusWaivedWhileRunning {
		earlyAgreementReview = savedEarlyAgreementReview{ProposalRevision: base.card.RequestRevision}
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
			workspaceLayout, err = readProjectDiagramLayout(ctx, wsDir, wsDev, wsIno, repo, prefix, commit)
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
	if base.systemEval != nil {
		if isCompleteStudioDraft(base.systemEval) {
			if revTargets == nil {
				revTargets = make(map[string]map[string]string, 1)
			}
			revTargets[rev] = allTargetFingerprints(base.systemEval)
		}
	}
	var revOrder []string
	if base.systemEval != nil || len(record.revisionOrder) > 0 {
		revOrder = recordRevisionOrder(record.revisionOrder, rev)
	}
	// Adopting empties the proposal slot; the adopted revision carries no
	// approval, since the user has approved no result of it.
	saved := storedChangeCard{
		card:                 confirmed,
		owner:                record.owner,
		designCommit:         base.designCommit,
		designDeps:           maps.Clone(base.designDeps),
		stories:              cloneStorySummaries(base.stories),
		architecture:         base.architecture,
		systemEval:           base.systemEval,
		madeFrom:             base.madeFrom,
		baselineCommit:       base.baselineCommit,
		baselineDesignCommit: base.baselineDesignCommit,
		baselineEval:         base.baselineEval,
		skepticStatus:        effectiveSkepticStatus,
		skepticPass:          base.skepticPass,
		earlyAgreementReview: earlyAgreementReview,
		skepticFindings:      cloneSkepticFindings(base.skepticFindings),
		decisionAnswers:      cloneDecisionAnswers(base.decisionAnswers),
		pendingOptionChecks:  maps.Clone(base.pendingOptionChecks),
		verifiedTransitions:  slices.Clone(base.verifiedTransitions),
		revisionTargets:      revTargets,
		revisionOrder:        revOrder,
		draftSeq:             base.draftSeq,
		diagramLayouts:       cloneRawMessageMap(record.diagramLayouts),
		agreedLayoutJSON:     layoutJSON,
		designUpdates:        record.designUpdates,
		designHistory:        record.designHistory,
		editableDocuments:    record.editableDocuments,
	}
	saved.rememberDesign(record.revisionInForce())
	if adopting {
		saved.rememberDesign(*record.proposed)
	}
	// A replay of an already agreed revision returned above. Only a new
	// agreement writes preferences before the queue can act on it.
	if saveChoices != nil {
		if err := saveChoices(); err != nil {
			return storedChangeCard{}, false, err
		}
	}
	if err := c.cards.save(saved); err != nil {
		return storedChangeCard{}, false, err
	}
	return saved, true, nil
}
