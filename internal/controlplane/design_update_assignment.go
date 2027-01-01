// This file prepares each accepted Design update for the project's Architect.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/renameat"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/sys/unix"
)

// designUpdateInputs contains private working inputs which the Architect copies
// into its usual draft. It does not share the person's editable files.
const designUpdateInputs = "design-update-inputs"

// designUpdateAssignedRefresh tells the Architect to evaluate the supplied
// source before publishing it with revise_change.
const designUpdateAssignedRefresh = "refresh_design_update_then_revise_change"

// TakeDesignUpdate assigns the oldest unfinished input and prepares its text
// against the current proposal. A retry for the same assignment keeps its
// input. The result also carries this Architect's undelivered person
// answers, drained once at finalize like every work read.
func (c *ControlPlane) TakeDesignUpdate(
	ctx context.Context, p *genhighbay.TakeDesignUpdatePayload,
) (*genhighbay.DesignUpdateAssignment, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	assignment, err := c.takeDesignUpdate(ctx, p)
	if err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.take_design_update_answers")
	defer span.End()
	assignment.Answers = c.drainPersonAnswers(ctx, span, principal)
	return assignment, nil
}

// takeDesignUpdate is TakeDesignUpdate without the answers delivery; the
// exported read owns the single drain at finalize.
func (c *ControlPlane) takeDesignUpdate(
	ctx context.Context, p *genhighbay.TakeDesignUpdatePayload,
) (_ *genhighbay.DesignUpdateAssignment, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.RLock()
	record, err := c.ownedCard(principal, p.ChangeID)
	var brief briefRecord
	if err == nil && record.openArchitectureRepair() != nil {
		err = genhighbay.MakeConflict(errors.New("This feature waits for its separate drawing review. Open the original feature to see its next step."))
	}
	if err == nil {
		brief, _, err = c.cards.loadBrief(p.ChangeID)
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	update := record.firstUnfinishedDesignUpdate()
	if update == nil {
		return &genhighbay.DesignUpdateAssignment{Work: genhighbay.NewDesignUpdateWorkIdle(&genhighbay.DesignUpdateAssignmentIdle{})}, nil
	}
	if update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindNeedsAttention {
		return waitingDesignUpdate(update.Item.UpdateID), nil
	}
	applyWith := designUpdateApplyWith(record, *update, brief.ArchitectureRepairFor != "")
	revision := record.latest().card.RequestRevision
	directory := c.cards.designUpdateInputPath(p.ChangeID, update.Item.UpdateID, revision)
	projectRefresh, _ := update.Item.Input.AsProjectRefresh()
	var predecessors proposalPredecessors
	var programs agreementPrograms
	var attention *genhighbay.DesignUpdateObstacle
	if projectRefresh != nil {
		c.mu.RLock()
		predecessors, err = c.proposalRefreshPredecessors(record)
		var refusal error
		if err == nil {
			refusal = predecessors.require(projectRefresh.Source)
			if refusal == nil {
				programs, err = c.proposalRefreshPrograms(record, predecessors)
			}
		}
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if refusal == nil && programs.refusal != "" {
			refusal = genhighbay.MakeConflict(errors.New(programs.refusal))
		}
		if refusal == nil {
			refusal = c.checkProgramHistories(ctx, programs.grants, string(projectRefresh.Source.ProjectCommit))
			if refusal != nil && !expectedRequestRefusal(refusal) {
				return nil, genhighbay.MakeUnavailable(refusal)
			}
		}
		if refusal != nil {
			if update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying {
				return nil, refusal
			}
			attention = proposalRefreshAttention(refusal.Error())
		}
	}
	if update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying {
		if update.legacyOverlapApplying() {
			return waitingDesignUpdate(update.Item.UpdateID), nil
		}
		if update.AppliedFrom != revision {
			return nil, genhighbay.MakeConflict(errors.New("the proposal changed after this Design update was taken; reopen the update"))
		}
		return assignedDesignUpdate(update, revision, applyWith, directory, projectRefresh), nil
	}
	var files map[string]string
	var refresh *proposalRefreshSource
	if attention == nil {
		var overlaps designOverlaps
		files, refresh, attention, err = c.prepareDesignUpdateSource(ctx, record, *update, &overlaps)
		if err != nil {
			return nil, err
		}
		if attention == nil {
			review, unreadable := overlaps.review(revision)
			approved := update.ApprovedOverlap
			if approved != nil && approved.RequestRevision != revision {
				approved = nil
			}
			switch {
			case unreadable != nil:
				attention = unreadable
			case approved != nil && !reflect.DeepEqual(review, approved):
				// Never reuse the same update and revision for a different
				// review. An older browser tab could still present that identity.
				obstacle := genhighbay.NewDesignUpdateObstacleConflictUnavailable(
					&genhighbay.DesignOverlapUnavailable{
						RequestRevision: revision,
						Reason:          "The overlap no longer matches the review. Stop this update and request it again against the current proposal.",
					},
				)
				attention = &obstacle
			case review != nil && approved == nil:
				obstacle := genhighbay.NewDesignUpdateObstacleConflict(review)
				attention = &obstacle
			}
		}
	}
	var prepared string
	if attention == nil {
		commit := record.latest().designCommit
		if restore, ok := update.Item.Input.AsRestore(); ok {
			commit = record.designAtRevision(restore.TargetRevision)
		}
		if refresh != nil {
			refresh.earlier = predecessors.edits
		}
		if attention == nil {
			prepared, err = c.cards.stageDesignUpdateInputs(
				ctx, *update, files, commit, applyWith == designUpdateAssignedRefresh, refresh,
			)
			var conflict *proposalRefreshEmbeddedConflict
			var earlierConflict *proposalEarlierEditConflict
			if errors.As(err, &conflict) || errors.As(err, &earlierConflict) {
				attention, err = proposalRefreshAttention(err.Error()), nil
			}
		}
		if err != nil {
			return nil, err
		}
		if prepared != "" {
			defer func() { retErr = errors.Join(retErr, os.RemoveAll(prepared)) }()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return nil, err
	}
	if current.openArchitectureRepair() != nil {
		return nil, genhighbay.MakeConflict(errors.New("This feature waits for its separate drawing review. Open the original feature to see its next step."))
	}
	first := current.firstUnfinishedDesignUpdate()
	if first == nil || first.Item.UpdateID != update.Item.UpdateID ||
		current.latest().card.RequestRevision != revision || first.Item.Status.Kind() != genhighbay.DesignUpdateStateKindPending ||
		!sameDesignUpdatePreparation(update, first) {
		return nil, genhighbay.MakeConflict(errors.New("the Design update or current proposal changed while it was being prepared"))
	}
	if projectRefresh != nil && attention == nil {
		predecessors, err := c.proposalRefreshPredecessors(current)
		if err != nil {
			return nil, err
		}
		if refusal := predecessors.require(projectRefresh.Source); refusal != nil {
			attention = proposalRefreshAttention(refusal.Error())
		} else {
			currentPrograms, err := c.proposalRefreshPrograms(current, predecessors)
			if err != nil {
				return nil, err
			}
			if refusal := programs.admit(currentPrograms); refusal != nil {
				attention = proposalRefreshAttention(refusal.Error())
			}
		}
	}
	if attention != nil {
		first.ApprovedOverlap, first.LegacyResolveAgainst = nil, ""
		first.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
			Attention: *attention,
		})
		if err := c.cards.save(current); err != nil {
			return nil, err
		}
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
		return waitingDesignUpdate(first.Item.UpdateID), nil
	}
	// A pending row can still have scratch from a previous process or from
	// an assignment that asked a question. This claim owns the next source.
	if err := c.cards.removeDesignUpdateInputs(directory); err != nil {
		return nil, err
	}
	if err := c.cards.publishDesignUpdateInputs(prepared, directory); err != nil {
		return nil, err
	}
	first.AppliedFrom = revision
	first.LegacyResolveAgainst = ""
	if first.ApprovedOverlap != nil && first.ApprovedOverlap.RequestRevision != revision {
		first.ApprovedOverlap = nil
	}
	first.Item.Status = genhighbay.NewDesignUpdateStateApplying(&genhighbay.DesignUpdateApplying{})
	if err := c.cards.save(current); err != nil {
		return nil, err
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	return assignedDesignUpdate(first, revision, applyWith, directory, projectRefresh), nil
}

// prepareDesignUpdateSource derives the candidate and overlap evidence from
// one pinned update. The caller decides whether to review or stage the files.
func (c *ControlPlane) prepareDesignUpdateSource(
	ctx context.Context, record storedChangeCard, update savedDesignUpdate, overlaps *designOverlaps,
) (map[string]string, *proposalRefreshSource, *genhighbay.DesignUpdateObstacle, error) {
	files, attention, err := c.prepareDesignUpdate(ctx, record, update, overlaps)
	if err != nil || attention != nil {
		return files, nil, attention, err
	}
	projectRefresh, ok := update.Item.Input.AsProjectRefresh()
	if !ok {
		return files, nil, nil, nil
	}
	refresh, attention, err := c.prepareProposalRefresh(
		ctx, record.latest(), files, string(projectRefresh.Source.ProjectCommit), overlaps,
	)
	return files, refresh, attention, err
}

// ReportDesignUpdateAttention records why the assigned update cannot advance.
func (c *ControlPlane) ReportDesignUpdateAttention(
	ctx context.Context, p *genhighbay.ReportDesignUpdateAttentionPayload,
) (*genhighbay.DesignUpdateAcknowledged, error) {
	if err := p.Attention.Validate(); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	update, err := c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, record storedChangeCard) (bool, error) {
		revision := record.latest()
		if update.legacyOverlapApplying() {
			return false, genhighbay.MakeConflict(errors.New("this assignment is held for a complete overlap review"))
		}
		if revision.card.RequestRevision != p.RequestRevision || update.AppliedFrom != p.RequestRevision ||
			update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying {
			return false, genhighbay.MakeConflict(errors.New("this Design update is not assigned against that revision"))
		}
		var attention genhighbay.DesignUpdateObstacle
		if question, ok := p.Attention.AsOpenedQuestion(); ok {
			var found *genhighbay.StudioDecision
			if revision.systemEval != nil {
				found = findDecision(revision.systemEval.Decisions, question.QuestionID)
			}
			if found == nil {
				return false, genhighbay.MakeUnprocessable(errors.New("choose an existing Decision on the current proposal"))
			}
			attention = genhighbay.NewDesignUpdateObstacleOpenedQuestion(&genhighbay.DesignUpdateObstacleBranchOpenedQuestion{
				QuestionID: found.Key,
				Prompt:     found.Prompt,
			})
		} else {
			refusal, _ := p.Attention.AsCannotApply()
			attention = genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{
				Reason: refusal.Reason,
			})
		}
		update.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{Attention: attention})
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return &genhighbay.DesignUpdateAcknowledged{UpdateID: update.UpdateID}, nil
}

// prepareDesignUpdate applies mechanical edits before the Architect works on
// semantics. Overlapping edits and restores against an older proposal need
// the person. Outside edits to generated blocks leave those blocks intact.
func (c *ControlPlane) prepareDesignUpdate(
	ctx context.Context, record storedChangeCard, update savedDesignUpdate, overlaps *designOverlaps,
) (map[string]string, *genhighbay.DesignUpdateObstacle, error) {
	latest := record.latest()
	_, refresh := update.Item.Input.AsProjectRefresh()
	if refresh {
		base, _ := update.Item.Base.From.AsRevision()
		if base.RequestRevision != latest.card.RequestRevision {
			return nil, proposalRefreshAttention("The proposal changed while this request waited. Cancel this Design update, then reopen the current proposal."), nil
		}
	}
	if request, ok := update.Item.Input.AsChangeRequest(); ok {
		attention, err := record.designChangeRequestAttention(latest, request.Subject.Target)
		if err != nil || attention != nil {
			return nil, attention, err
		}
	}
	if response, ok := update.Item.Input.AsResolveQuestionAnswer(); ok {
		if record.questionAnswerResponseCurrent(response) {
			return nil, nil, nil
		}
		attention := genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{
			Reason: "The proposal changed after you answered. Cancel this update and review the current proposal.",
		})
		return nil, &attention, nil
	}
	if restore, ok := update.Item.Input.AsRestore(); ok {
		base, _ := update.Item.Base.From.AsRevision()
		if base.RequestRevision != latest.card.RequestRevision {
			reason := "The design changed after this restore was requested."
			if note := latest.card.RevisionNote; note != nil {
				reason += fmt.Sprintf(" Restoring this version would also replace the change described as %q.", *note)
			}
			reason += " Cancel this update and review the current design before restoring again."
			attention := genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{
				Reason: reason,
			})
			return nil, &attention, nil
		}
		files, _, err := c.cards.readDesignCommit(ctx, record.designAtRevision(restore.TargetRevision))
		return files, nil, err
	}
	files, err := c.cards.readOverlapSnapshot(ctx, latest.designCommit, overlaps)
	if refresh && errors.Is(err, gitread.ErrMissingObject) {
		recordProposalComparisonError(ctx, err, "read the saved proposal for an accepted update")
		return nil, proposalRefreshAttention(
			"Highbay can’t read the saved proposal’s files. Withdraw this request, then ask the Architect to update the draft and publish a new proposal.",
		), nil
	}
	if err != nil {
		return nil, nil, err
	}
	if edit, ok := update.Item.Input.AsDocumentEdit(); ok {
		_, err := c.prepareDesignDocument(ctx, record, update, edit, files, overlaps)
		return files, nil, err
	}
	if undo, ok := update.Item.Input.AsUndo(); ok {
		item := record.designUpdate(undo.TargetUpdateID)
		applied, _ := item.Item.Status.AsApplied()
		before, err := c.cards.readOverlapSnapshot(ctx, record.designAtRevision(item.AppliedFrom), overlaps)
		if err != nil {
			return nil, nil, err
		}
		after, err := c.cards.readOverlapSnapshot(ctx, record.designAtRevision(applied.RequestRevision), overlaps)
		if err != nil {
			return nil, nil, err
		}
		for _, path := range designPaths(nil, before, after) {
			// Undo the authored edit while keeping the latest saved evidence.
			generatedSources := [2]string{before[path], files[path]}
			if err := overlaps.apply(ctx, files, path,
				designFileAt(after, path), designFileAt(before, path), generatedSources,
			); err != nil {
				return nil, nil, err
			}
		}
	}
	return files, nil, nil
}

// prepareDesignDocument reconciles the person's accepted text with the saved
// proposal. An outside change to generated blocks still needs interpretation.
func (c *ControlPlane) prepareDesignDocument(
	ctx context.Context, record storedChangeCard, update savedDesignUpdate,
	edit *genhighbay.DesignUpdateEditBranchDocumentEdit, files map[string]string,
	overlaps *designOverlaps,
) (bool, error) {
	base, err := c.designUpdateMarkdown(ctx, record, update.Item.Base, edit.Path)
	if err != nil {
		return false, err
	}
	if update.Item.Source == "outside_file" && !generatedBlocksMatch(base, edit.Markdown) {
		return false, nil
	}
	// The proposal supplies the current evidence when it has a section the
	// saved edit also carried from its base.
	generatedSources := [2]string{edit.Markdown, files[edit.Path]}
	err = overlaps.apply(ctx, files, edit.Path,
		designFile{text: base, present: true}, designFile{text: edit.Markdown, present: true}, generatedSources)
	return err == nil, err
}

// designUpdateInputPath identifies one update prepared against one proposal.
func (s *cardStore) designUpdateInputPath(changeID, updateID, revision string) string {
	key := sha256.Sum256([]byte(changeID + "\x00" + updateID + "\x00" + revision))
	return filepath.Join(s.dir, designUpdateInputs, fmt.Sprintf("%x", key))
}

// stageDesignUpdateInputs builds a complete source tree before it becomes visible.
func (s *cardStore) stageDesignUpdateInputs(
	ctx context.Context, update savedDesignUpdate, files map[string]string, sourceCommit string,
	includeSuite bool, refresh *proposalRefreshSource,
) (_ string, retErr error) {
	directory, err := os.MkdirTemp(s.dir, ".design-update-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, os.RemoveAll(directory))
		}
	}()
	input, err := architectUpdateInput(update.Item)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(directory, "update.json"), input, 0o600); err != nil {
		return "", err
	}
	source := filepath.Join(directory, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	original, entryDir, err := s.readAuthoredDesignInputs(ctx, sourceCommit)
	if err != nil {
		return "", err
	}
	if err := s.writeAssignedDesign(ctx, root, sourceCommit, entryDir, original, files); err != nil {
		return "", err
	}
	if refresh != nil {
		if err := refresh.writeEmbedded(ctx, root, original, entryDir); err != nil {
			return "", err
		}
	}
	if includeSuite {
		suite, err := s.readDraftSuiteCommit(ctx, sourceCommit)
		if err != nil {
			return "", err
		}
		if len(suite) != 0 {
			if err := writeDraftSuiteToBuild(root, suite); err != nil {
				return "", err
			}
		}
	}
	if refresh != nil {
		if err := s.writeEarlierProposalEdits(ctx, root, entryDir, refresh.earlier); err != nil {
			return "", err
		}
	}
	stage, err := os.Open(directory)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, stage.Close()) }()
	var stat unix.Stat_t
	if err := unix.Fstat(int(stage.Fd()), &stat); err != nil {
		return "", err
	}
	if err := syncDirTreeFD(int(stage.Fd()), uint64(stat.Dev)); err != nil {
		return "", err
	}
	return directory, nil
}

// writeAssignedDesign writes authored files, their committed assets and the
// Go manifests into a source the Architect can edit.
func (s *cardStore) writeAssignedDesign(
	ctx context.Context, root *os.Root, sourceCommit, entryDir string,
	original, files map[string]string,
) (retErr error) {
	authored, manifests := splitAuthoredAndManifests(files, entryDir)
	if len(original) > 0 && len(authored) > 0 {
		assets := gitread.NewModuleSource(ctx, filepath.Join(s.dir, designRepoName), "", sourceCommit)
		defer func() { retErr = errors.Join(retErr, assets.Close()) }()
		if err := writeDesignAssets(ctx, root, original, assets, entryDir); err != nil {
			return err
		}
	}
	if err := writeBuildDesign(ctx, root, authored, entryDir); err != nil {
		return err
	}
	for path, text := range manifests {
		if err := root.WriteFile(path, []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// architectAnswer contains the choice the Architect can act on. Highbay
// checks the proposal revision when applying the result.
type architectAnswer struct {
	DecisionKey string `json:"decision_key"`
	Answer      string `json:"answer"`
	Selection   string `json:"selection"`
}

// architectUpdateInput writes accepted words with the assignment. A revision
// bound to an individual choice is a control-plane check.
func architectUpdateInput(update genhighbay.DesignUpdate) ([]byte, error) {
	var input json.RawMessage
	var err error
	if answers, ok := update.Input.AsAnswer(); ok {
		choices := make([]architectAnswer, 0, len(answers.Choices))
		for _, choice := range answers.Choices {
			choices = append(choices, architectAnswer{choice.DecisionKey, choice.Answer, choice.Selection})
		}
		input, err = json.Marshal(struct {
			Kind    genhighbay.DesignUpdateEditKind `json:"kind"`
			Choices []architectAnswer               `json:"choices"`
		}{update.Input.Kind(), choices})
	} else {
		input, err = json.Marshal(update.Input)
	}
	if err != nil {
		return nil, err
	}
	var reply *architectAnswer
	if answer := update.Reply; answer != nil {
		reply = &architectAnswer{answer.DecisionKey, answer.Answer, answer.Selection}
	}
	return json.MarshalIndent(struct {
		genhighbay.DesignUpdate
		Input json.RawMessage
		Reply *architectAnswer `json:",omitempty"`
	}{DesignUpdate: update, Input: input, Reply: reply}, "", "  ")
}

// publishDesignUpdateInputs installs the prepared source without overwriting
// any other directory. The card lock protects the assignment claim.
func (s *cardStore) publishDesignUpdateInputs(prepared, path string) (retErr error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	if err := root.MkdirAll(designUpdateInputs, 0o700); err != nil {
		return err
	}
	stages, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, stages.Close()) }()
	targets, err := root.Open(designUpdateInputs)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, targets.Close()) }()
	err = renameat.NoReplace(int(stages.Fd()), filepath.Base(prepared), int(targets.Fd()), filepath.Base(path))
	if err != nil {
		return err
	}
	return errors.Join(targets.Sync(), stages.Sync())
}

// removeDesignUpdateInputs removes one server-owned assignment input. Paths
// issued to the person's editor belong to a different directory.
func (s *cardStore) removeDesignUpdateInputs(directory string) (retErr error) {
	key := filepath.Base(directory)
	if !cardFileDigestPattern.MatchString(key) || filepath.Dir(directory) != filepath.Join(s.dir, designUpdateInputs) {
		return errors.New("invalid design update input directory")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	return root.RemoveAll(filepath.Join(designUpdateInputs, key))
}

// retireDesignUpdateInputs releases an assignment that was finished in the
// saved card. The caller holds the card lock so no newer claim uses the path.
func (c *ControlPlane) retireDesignUpdateInputs(ctx context.Context, changeID string, update *savedDesignUpdate) {
	if update.AppliedFrom == "" {
		return
	}
	c.retireAssignedStoryRefresh(designUpdateRefreshTarget{
		changeID: changeID, updateID: update.Item.UpdateID, revision: update.AppliedFrom,
	})
	brief, _, err := c.cards.loadBrief(changeID)
	if err == nil && brief.ArchitectureRepairFor != "" {
		// A completed update may be the drawing review's next writable
		// source. A closed assignment can still hold unpublished edits.
		return
	}
	directory := c.cards.designUpdateInputPath(changeID, update.Item.UpdateID, update.AppliedFrom)
	if err == nil {
		err = c.cards.removeDesignUpdateInputs(directory)
	}
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.retire_design_update_input")
		defer span.End()
		span.RecordError(err)
		span.SetStatus(codes.Error, "retire design update input")
	}
}

// recoverDesignUpdateInputs removes assignment directories left after a
// crash. Only saved applying rows still own a directory at server startup.
func (s *cardStore) recoverDesignUpdateInputs() (retErr error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	entries, err := fs.ReadDir(root.FS(), designUpdateInputs)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	records, unreadable, err := s.scan()
	if err != nil {
		return err
	}
	if len(unreadable) > 0 {
		return errors.New("a Change Card could not be read to recover assigned design files")
	}
	active := make(map[string]bool)
	for _, record := range records {
		brief, _, err := s.loadBrief(record.card.ChangeID)
		if err != nil {
			return err
		}
		if brief.ArchitectureRepairFor != "" {
			for _, update := range record.designUpdates {
				if update.AppliedFrom != "" {
					path := s.designUpdateInputPath(record.card.ChangeID, update.Item.UpdateID, update.AppliedFrom)
					active[filepath.Base(path)] = true
				}
			}
		}
		for _, update := range record.designUpdates {
			if update.keepLegacyOverlapInputs() {
				path := s.designUpdateInputPath(record.card.ChangeID, update.Item.UpdateID, update.AppliedFrom)
				active[filepath.Base(path)] = true
			}
		}
		update := record.firstUnfinishedDesignUpdate()
		if update != nil && update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying {
			path := s.designUpdateInputPath(record.card.ChangeID, update.Item.UpdateID, update.AppliedFrom)
			active[filepath.Base(path)] = true
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !cardFileDigestPattern.MatchString(name) || active[name] {
			continue
		}
		if err := root.RemoveAll(filepath.Join(designUpdateInputs, name)); err != nil {
			return fmt.Errorf("remove expired design update input: %w", err)
		}
	}
	return nil
}

// waitingDesignUpdate names a row needing the person and keeps its text local.
func waitingDesignUpdate(updateID string) *genhighbay.DesignUpdateAssignment {
	return &genhighbay.DesignUpdateAssignment{
		Work: genhighbay.NewDesignUpdateWorkWaiting(&genhighbay.DesignUpdateAcknowledged{UpdateID: updateID}),
	}
}

// designUpdateNeedsStoryRefresh is the one rule deciding whether
// publishing an assigned update requires a succeeded Story refresh.
// TakeDesignUpdate reports it as apply_with, and revise_change refuses a
// missing refresh op by the same rule, so the field and the refusal
// cannot disagree. Every kind refreshes first, except saved responses to
// earlier agreements: a response about an acceptance example or a
// preserved behavior changes only the Change Card (see
// cardOnlyDesignUpdate, the one list of card-only kinds), so it revises
// directly; a saved response to an earlier Change Card question also
// revises directly for an approved removal or a chosen replacement
// answer (a designed latest proposal never still carries the question,
// so those cases never need the refresh), and keeping the earlier answer
// revises directly only until the latest proposal has an evaluated
// design to refresh.
func designUpdateNeedsStoryRefresh(record storedChangeCard, update savedDesignUpdate) bool {
	if kind := update.Item.Input.Kind(); cardOnlyDesignUpdate(kind) &&
		kind != genhighbay.DesignUpdateEditKindResolveQuestionAnswer {
		return false
	}
	response, ok := update.Item.Input.AsResolveQuestionAnswer()
	if !ok {
		return true
	}
	if response.Response.Kind() != genhighbay.QuestionAnswerResponseKindKeep {
		return false
	}
	revision := record.latest()
	return revision.evaluation.hasEvaluation(revision.systemEval)
}

// designUpdateApplyWith names the publishing follow-up for an assigned
// update. Drawing reviews use the assigned source so their updates never
// enter the ordinary draft.
func designUpdateApplyWith(record storedChangeCard, update savedDesignUpdate, drawingReview bool) string {
	if withdrawableDesignRequest(update.Item.Input) ||
		(record.latest().madeFrom.reviewedProjectCommit() != "" && designUpdateNeedsStoryRefresh(record, update)) ||
		(drawingReview && designUpdateNeedsStoryRefresh(record, update)) {
		return designUpdateAssignedRefresh
	}
	if designUpdateNeedsStoryRefresh(record, update) {
		return "refresh_story_then_revise_change"
	}
	return "revise_change"
}

// assignedDesignUpdate tells the Architect where to read the prepared source and request.
func assignedDesignUpdate(
	update *savedDesignUpdate, revision, applyWith, directory string,
	refresh *genhighbay.DesignUpdateEditBranchProjectRefresh,
) *genhighbay.DesignUpdateAssignment {
	work := &genhighbay.DesignUpdateWorkBranchApplying{
		UpdateID: update.Item.UpdateID, RequestRevision: revision, ApplyWith: applyWith,
		InputDirectory: filepath.Join(directory, "source"), AcceptedInputPath: filepath.Join(directory, "update.json"),
		ResolvedConflicts: []string{},
	}
	if review := update.ApprovedOverlap; review != nil {
		for _, file := range review.Files {
			work.ResolvedConflicts = append(work.ResolvedConflicts, file.Path)
		}
	}
	if refresh != nil {
		work.TargetCommit = &refresh.Source.ProjectCommit
	}
	return &genhighbay.DesignUpdateAssignment{Work: genhighbay.NewDesignUpdateWorkApplying(work)}
}
