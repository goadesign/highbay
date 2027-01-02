// This file accepts a brief, lets its owner recover it, and supplies it to the Architect.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// SubmitBrief saves the person's brief and files before requesting a wake. A failed
// wake leaves the saved brief available for the workspace's Send to Architect action.
func (c *ControlPlane) SubmitBrief(ctx context.Context, p *genhighbay.SubmitBriefPayload) (
	*genhighbay.SubmittedBrief, error,
) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated browser session is required"))
	}
	key := strings.ToLower(p.SubmissionKey)
	changeID := briefIdentity(principal.ID, "browser", key, 0)
	brief, created, err := c.acceptBrowserBrief(ctx, principal.ID, changeID, key, p, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if created && c.team.Service != nil {
		if err := c.sendInitialBriefNotice(ctx, brief); err != nil {
			trace.SpanFromContext(ctx).AddEvent("brief_saved_wake_failed")
		}
	}
	return c.submittedBriefResponse(ctx, brief), nil
}

// RecoverBriefSubmission finds a saved browser submission without uploading the files again.
func (c *ControlPlane) RecoverBriefSubmission(
	ctx context.Context, p *genhighbay.RecoverBriefSubmissionPayload,
) (*genhighbay.BriefSubmissionRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated browser session is required"))
	}
	changeID := briefIdentity(principal.ID, "browser", strings.ToLower(p.SubmissionKey), 0)
	brief, found, err := c.lookupOwnedBrief(principal.ID, changeID)
	if err != nil {
		return nil, err
	}
	var result genhighbay.BriefSubmissionRecord
	if found {
		result.Submission.SetSaved(c.submittedBriefResponse(ctx, brief))
	} else {
		result.Submission.SetUnsubmitted(&genhighbay.UnsubmittedBrief{})
	}
	return &result, nil
}

// ReadSubmittedBrief returns the saved words and metadata without recording an Architect read.
func (c *ControlPlane) ReadSubmittedBrief(ctx context.Context, p *genhighbay.ReadSubmittedBriefPayload) (
	*genhighbay.SubmittedBrief, error,
) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated principal is required"))
	}
	brief, err := c.readSubmittedText(ctx, principal.ID, p.ChangeID)
	if err != nil {
		return nil, err
	}
	result := c.submittedBriefResponse(ctx, brief)
	if p.CorrectionDetails != nil && *p.CorrectionDetails {
		result.Feedback = brief.feedback()
	}
	return result, nil
}

// SendBriefToArchitect wakes an Architect for an existing change, without
// resubmitting it. The click reads the checkout again, and the request's
// actions on that reading decide: a Retry they offer sends the notice, and a
// first notice Highbay could not confirm that they no longer offer to retry,
// for example after HEAD moved, is refused without waking anyone.
func (c *ControlPlane) SendBriefToArchitect(
	ctx context.Context, p *genhighbay.SendBriefToArchitectPayload,
) error {
	brief, err := c.readOwnedBrief(ctx, p.ChangeID)
	if err != nil {
		return err
	}
	work, _, err := c.readArchitectureBriefWork(brief)
	if err != nil {
		return err
	}
	if work.state != architectureBriefOrdinary {
		if err := work.requireOpen(); err != nil {
			return genhighbay.MakeUnprocessable(err)
		}
		err := c.deliverRepositoryBrief(ctx, brief.ChangeID, work.commit, true)
		if expectedRequestRefusal(err) {
			return genhighbay.MakeUnprocessable(err)
		}
		return err
	}
	reading, err := c.briefNoticeAdoption(ctx, brief)
	if err != nil {
		return err
	}
	if briefNeedsMigration(brief) {
		c.workspaceMu.RLock()
		defer c.workspaceMu.RUnlock()
		return c.deliverMigrationNotice(ctx, migrationChangeID(brief), true)
	}
	if brief.Delivery != nil && brief.Delivery.Migration != nil {
		return c.deliverMigratedFeature(ctx, brief, true)
	}
	// A retry offered while checks still run sends the notice before drafting is allowed.
	if brief.Delivery != nil && c.briefActions(brief, reading, nil).Notice == "retry" {
		err := c.deliverRepositoryBrief(ctx, brief.ChangeID, brief.Delivery.Commit, true)
		if expectedRequestRefusal(err) {
			return genhighbay.MakeUnprocessable(err)
		}
		return err
	}
	if brief.Delivery != nil && brief.firstNoticeUnconfirmed() {
		// Nothing can be sent or reused for this notice here: the checkout's
		// own refusal names the step, and otherwise, as on a branch with no
		// commit or once first use ended, the request no longer offers Retry.
		if err := requireBriefAdoption(brief, reading.adoption); err != nil {
			return err
		}
		return retryNoLongerOffered()
	}
	return c.deliverBriefWhenReady(ctx, brief, reading.adoption, true)
}

// BeginChange saves the request from this Architect session, then opens it
// after releasing the card lock so GetBrief can settle delivery as usual.
func (c *ControlPlane) BeginChange(ctx context.Context, p *genhighbay.BeginChangePayload) (
	*genhighbay.BegunChange, error,
) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.CallerID == "" || principal.Kind != CallerGuide {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect session is required"))
	}
	brief, err := c.saveSessionBrief(ctx, principal, p.Brief)
	if err != nil {
		return nil, err
	}
	return c.openSavedBrief(ctx, brief), nil
}

// BeginMigrationChange opens the migration the owner chose. Its change ID
// lets another Architect session reopen the same request.
func (c *ControlPlane) BeginMigrationChange(
	ctx context.Context, p *genhighbay.BeginMigrationChangePayload,
) (*genhighbay.BegunChange, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerGuide || principal.ID != c.team.Owner || principal.CallerID == "" {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect session is required"))
	}
	brief, err := c.saveMigrationBrief(ctx, principal, p)
	if err != nil {
		return nil, err
	}
	return c.openSavedBrief(ctx, brief), nil
}

// saveSessionBrief reuses the original words until the Architect proposes a change.
func (c *ControlPlane) saveSessionBrief(
	ctx context.Context, principal Principal, words string,
) (briefRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// The authenticated session and exact normalized request narrow the replay check
	// to this request's previous identities. Unrelated changes are never inspected.
	request := fmt.Sprintf("%q %q", principal.CallerID, strings.TrimSpace(words))
	for ordinal := 0; ; ordinal++ {
		if err := ctx.Err(); err != nil {
			return briefRecord{}, err
		}
		changeID := briefIdentity(principal.ID, "architect", request, ordinal)
		existing, found, err := c.cards.loadBrief(changeID)
		if err != nil {
			return briefRecord{}, err
		}
		if found {
			if existing.Owner != principal.ID {
				return briefRecord{}, errors.New("saved brief belongs to another owner")
			}
			_, proposed, err := c.cards.load(changeID)
			if err != nil {
				return briefRecord{}, err
			}
			if proposed {
				continue
			}
			return existing, nil
		}
		brief := briefRecord{
			ChangeID: changeID, Owner: principal.ID, SubmissionKey: changeID,
			Brief: words, Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		}
		return brief, c.cards.saveBrief(brief, nil)
	}
}

// openSavedBrief never turns a successful save into a reason to submit again.
// Both request starts use GetBrief so delivery and the next step agree on replay.
func (c *ControlPlane) openSavedBrief(ctx context.Context, saved briefRecord) *genhighbay.BegunChange {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.open_saved_brief",
		trace.WithAttributes(attribute.String("highbay.change_id", saved.ChangeID)))
	defer span.End()
	p := &genhighbay.GetBriefPayload{ChangeID: saved.ChangeID}
	brief, err := c.GetBrief(ctx, p)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "open saved request")
		return &genhighbay.BegunChange{
			Request: genhighbay.NewRequestOpeningSavedOnly(&genhighbay.UnopenedBrief{
				Revision: saved.revision(), GetBrief: p,
			}),
		}
	}
	return &genhighbay.BegunChange{Request: genhighbay.NewRequestOpeningOpened(brief)}
}

// GetBrief returns the change owner's original inputs to the Architect or
// Skeptic. Only the Architect's read settles the first notice and updates the
// follow-up Highbay owes. A step for the person leaves the read time unset.
func (c *ControlPlane) GetBrief(ctx context.Context, p *genhighbay.GetBriefPayload) (
	*genhighbay.ArchitectBrief, error,
) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || (principal.Kind != CallerGuide && principal.Kind != CallerSkeptic) {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect or Skeptic session is required"))
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	var insp repoclass.Inspection
	var target adoptionTarget
	if principal.Kind == CallerGuide && principal.ID == c.team.Owner {
		var err error
		if insp, target, err = c.inspectFirstUseRepository(ctx); err != nil {
			return nil, err
		}
	}
	result, err := c.readBriefForRole(ctx, principal, p.ChangeID, insp, target)
	if err != nil {
		return nil, err
	}
	if principal.Kind == CallerGuide {
		if result.RepairDrawings != nil {
			folder, err := c.prepareDrawingReviewDraft(ctx, principal.ID, p.ChangeID)
			if err != nil {
				return nil, err
			}
			result.RepairDrawings.DraftFolder = &folder
		} else {
			result.RepositoryDocuments, err = c.briefRepositoryDocuments(ctx, c.activeWorkspaceDir, result.RepositoryScope)
		}
	}
	return result, err
}

// readBriefForRole checks ownership and records delivery before the read-only
// repository lookup. The workspace lock keeps its directory stable throughout.
// The owner's Architect gets any first-use step from the current saved checks.
func (c *ControlPlane) readBriefForRole(
	ctx context.Context, principal Principal, changeID string, insp repoclass.Inspection, target adoptionTarget,
) (*genhighbay.ArchitectBrief, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return nil, err
	}
	if !found || brief.Owner != principal.ID {
		return nil, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	if briefNeedsMigration(brief) {
		return nil, migrationHoldsFeature()
	}
	var repairDrawings *genhighbay.RepairDrawingEvidence
	if brief.ArchitectureRepairFor != "" {
		repairDrawings, err = c.repairDrawingEvidence(ctx, principal, brief)
		if err != nil {
			return nil, err
		}
	}
	var continuedOn genhighbay.RepositoryCommit
	var proposed bool
	if principal.Kind == CallerGuide {
		var record storedChangeCard
		record, proposed, err = c.cards.loadWorkflow(changeID)
		if err != nil {
			return nil, err
		}
		if proposed {
			if repair := record.activeArchitectureRepair(); repair != nil {
				if repair.Refresh == nil {
					return nil, genhighbay.MakeUnprocessable(errors.New("Wait for the owner to continue this feature after its drawing review."))
				}
				work, err := c.cards.classifyArchitectureBrief(brief, record)
				if err != nil {
					return nil, err
				}
				if err := work.checkCheckout(ctx, brief); err != nil {
					return nil, err
				}
				continuedOn = repair.Refresh.Commit
			}
		}
	}
	if brief.Delivery != nil && brief.Delivery.Migration != nil {
		if err := c.requireMigrationCheckout(ctx, *brief.Delivery.Migration, brief.Delivery.Commit); err != nil {
			return nil, err
		}
	}
	reading, err := c.currentInspectedAdoption(insp, target)
	if err != nil {
		return nil, err
	}
	adoption := reading.adoption
	var outcomes *genhighbay.BriefOutcomes
	var scope *genhighbay.RepositoryScope
	if brief.Delivery != nil {
		scope = brief.Delivery.briefRepositoryScope.result()
	}
	nextAction := briefSetupAction(adoption, scope)
	if principal.Kind == CallerGuide {
		outcomes = brief.Outcomes
		nextAction = brief.architectNextAction(adoption, c.briefCommitChecks(ctx, adoption, brief.Delivery), proposed)
		if continuedOn != "" {
			nextAction = &genhighbay.BriefNextActionOutcome{
				Actor: "architect",
				Action: genhighbay.NewBriefNextActionContinueDesign(
					&genhighbay.ContinueDesign{Commit: continuedOn}),
			}
		}
		changed := brief.confirmFirstNotice()
		if brief.noteArchitectStep(nextAction) {
			changed = true
		}
		// The first read whose step belongs to the Architect, or to Highbay's
		// running checks, is the read the owner sees as the Architect working
		// on the request. A read while the owner must act still settles the
		// first notice above.
		if brief.ArchitectReadAt == nil && (nextAction == nil || nextAction.Actor != "person") {
			readAt := time.Now().UTC()
			brief.ArchitectReadAt = &readAt
			changed = true
		}
		if changed {
			if err := c.cards.replaceBriefManifest(brief); err != nil {
				return nil, err
			}
		}
	}
	files := make([]*genhighbay.ArchitectBriefFile, 0, len(brief.Attachments))
	for i, attachment := range brief.Attachments {
		files = append(files, &genhighbay.ArchitectBriefFile{
			Name: attachment.Name,
			Path: filepath.Join(c.cards.dir, briefsDirectory, briefDirectoryName(brief.ChangeID), briefFileName(i)),
		})
	}
	return &genhighbay.ArchitectBrief{
		ChangeID: brief.ChangeID, Brief: brief.Brief, Attachments: files, Outcomes: outcomes,
		Adoption: adoption, NextAction: nextAction, RepositoryScope: scope, RepairDrawings: repairDrawings,
		Revision: brief.revision(),
	}, nil
}

// RecordBriefOutcomes lets the Architect publish a correctable plan for the brief.
// A stale revision, existing proposal, or correction that protects the saved
// direction refuses a replacement. The result names the next step.
func (c *ControlPlane) RecordBriefOutcomes(
	ctx context.Context, p *genhighbay.RecordBriefOutcomesPayload,
) (*genhighbay.BriefDirectionStatus, error) {
	return c.updateBriefDirection(ctx, p.ChangeID, func(brief *briefRecord) (bool, error) {
		return c.recordBriefDirection(brief, p)
	})
}

// RecordBriefSourceReads adds private observations to the Architect's saved
// direction before its first proposal. The proposal and this write share the
// card lock. An exact replay before the proposal adds nothing.
func (c *ControlPlane) RecordBriefSourceReads(
	ctx context.Context, p *genhighbay.RecordBriefSourceReadsPayload,
) (*genhighbay.RecordBriefSourceReadsResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerGuide {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect session is required"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(p.ChangeID)
	if err != nil {
		return nil, err
	}
	if !found || brief.Owner != principal.ID {
		return nil, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	if brief.Outcomes == nil {
		return nil, genhighbay.MakeConflict(errors.New("include the first source reads in record_brief_outcomes"))
	}
	_, proposed, err := c.cards.loadWorkflow(brief.ChangeID)
	if err != nil {
		return nil, err
	}
	if proposed {
		return nil, genhighbay.MakeConflict(errors.New("report private source reads before saving the first proposal"))
	}
	direction := brief.Outcomes.Direction
	reads := includeBriefSourceReads(direction.SourceReads, p.SourceReads)
	added := len(reads) - len(direction.SourceReads)
	if added > 0 {
		direction.SourceReads = reads
		if err := c.cards.replaceBriefManifest(brief); err != nil {
			return nil, err
		}
	}
	return &genhighbay.RecordBriefSourceReadsResult{Added: added}, nil
}

// updateBriefDirection reads adoption and publishes the Architect's direction
// or correction with the next-step obligation from that same revision.
func (c *ControlPlane) updateBriefDirection(
	ctx context.Context, changeID string, apply func(*briefRecord) (bool, error),
) (*genhighbay.BriefDirectionStatus, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerGuide {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect session is required"))
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	var insp repoclass.Inspection
	var target adoptionTarget
	if principal.ID == c.team.Owner {
		var err error
		if insp, target, err = c.inspectFirstUseRepository(ctx); err != nil {
			return nil, err
		}
	}
	return c.saveBriefDirection(ctx, principal, changeID, insp, target, apply)
}

// saveBriefDirection saves the direction, any correction result and the
// follow-up together with the current saved checks. The caller holds the
// workspace read lock for the inspection.
func (c *ControlPlane) saveBriefDirection(
	ctx context.Context, principal Principal, changeID string, insp repoclass.Inspection, target adoptionTarget,
	apply func(*briefRecord) (bool, error),
) (*genhighbay.BriefDirectionStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return nil, err
	}
	if !found || brief.Owner != principal.ID {
		return nil, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	if briefNeedsMigration(brief) {
		return nil, migrationHoldsFeature()
	}
	reading, err := c.currentInspectedAdoption(insp, target)
	if err != nil {
		return nil, err
	}
	changed, err := apply(&brief)
	if err != nil {
		return nil, err
	}
	// A direction write refuses a proposed change, so the step has no proposal.
	result := brief.directionStatus(brief.architectNextAction(
		reading.adoption, c.briefCommitChecks(ctx, reading.adoption, brief.Delivery), false))
	// A report is the Architect holding the request, even without a read.
	if brief.confirmFirstNotice() {
		changed = true
	}
	if brief.noteArchitectStep(result.NextAction) {
		changed = true
	}
	if changed {
		if err := c.cards.replaceBriefManifest(brief); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// acceptBrowserBrief validates a replay against the immutable request under the
// store lock. A repository request passes admit, which refuses it before
// anything is saved, and claim, which starts its first check after the save in
// the same lock hold and cannot fail the saved request.
func (c *ControlPlane) acceptBrowserBrief(
	ctx context.Context, owner, changeID, key string, p *genhighbay.SubmitBriefPayload,
	original *briefSubmissionScope, admit func() (*briefDelivery, error), claim func(),
) (briefRecord, bool, error) {
	attachments := briefAttachmentInfo(p.Attachments)
	choices := make(map[string]*genhighbay.RoleAgentModel, 2)
	if p.ArchitectChoice != nil {
		choices["guide"] = p.ArchitectChoice
	}
	if p.SkepticChoice != nil {
		choices["skeptic"] = p.SkepticChoice
	}
	saveChoices := c.prepareAgentModels(ctx, choices)
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if found {
		if err := matchBrowserSubmission(brief, owner, key, p.Brief, attachments, original); err != nil {
			return briefRecord{}, false, err
		}
		return brief, false, nil
	}
	var delivery *briefDelivery
	if admit != nil {
		if delivery, err = admit(); err != nil {
			return briefRecord{}, false, err
		}
	}
	brief = briefRecord{
		ChangeID: changeID, Owner: owner, SubmissionKey: key,
		Brief: p.Brief, Attachments: attachments, SubmittedAt: time.Now().UTC(),
		Delivery: delivery, OriginalSubmission: original,
	}
	// An accepted brief proves the preferences have been saved. A repeated
	// submission already returned above and cannot overwrite a newer choice.
	if saveChoices != nil {
		if err := saveChoices(); err != nil {
			return briefRecord{}, false, err
		}
	}
	if err := c.cards.saveBrief(brief, p.Attachments); err != nil {
		return briefRecord{}, false, err
	}
	if err := c.acceptDesignCheckRetry(delivery); err != nil {
		return briefRecord{}, false, err
	}
	if claim != nil {
		claim()
	}
	return brief, true, nil
}

// matchBrowserSubmission accepts a repeated submission of the saved request
// and refuses one whose key already saved a different owner, words, files,
// repository scope or progress. original is the repeated submission's scope
// and progress, nil for a submission without a repository.
func matchBrowserSubmission(
	brief briefRecord, owner, key, words string, attachments []briefAttachment, original *briefSubmissionScope,
) error {
	if brief.Owner != owner || brief.SubmissionKey != key || brief.Brief != words ||
		!slices.Equal(brief.Attachments, attachments) || !sameSubmission(brief, original) {
		return genhighbay.MakeConflict(errors.New("this submission key already saved different input"))
	}
	return nil
}

// readOwnedBrief admits reads only for the authenticated project owner.
func (c *ControlPlane) readOwnedBrief(ctx context.Context, changeID string) (briefRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return briefRecord{}, genhighbay.MakeForbidden(errors.New("an authenticated principal is required"))
	}
	brief, found, err := c.lookupOwnedBrief(principal.ID, changeID)
	if err != nil {
		return briefRecord{}, err
	}
	if !found {
		return briefRecord{}, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	return brief, nil
}

// lookupOwnedBrief reads a brief as one authenticated owner, including a lookup by draft key.
func (c *ControlPlane) lookupOwnedBrief(owner, changeID string) (briefRecord, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	brief, found, err := c.cards.loadBrief(changeID)
	return brief, found && brief.Owner == owner, err
}

// checkProposalBrief verifies the scope the Architect read before publishing
// the proposal. The caller holds the card lock through the proposal write.
func (c *ControlPlane) checkProposalBrief(
	ctx context.Context, before briefRecord, snapshot refreshedSnapshot,
	authored map[string]string, outcomesRevision int64,
) error {
	current, found, err := c.cards.loadBrief(before.ChangeID)
	if err != nil {
		return err
	}
	if !found {
		return genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	work, err := c.cards.classifyArchitectureBrief(current, storedChangeCard{})
	if err != nil {
		return err
	}
	if err := work.requireOpen(); err != nil {
		return err
	}
	if err := work.checkCheckout(ctx, current); err != nil {
		return err
	}
	if err := current.checkProposalOutcomes(outcomesRevision); err != nil {
		return err
	}
	if (before.Delivery == nil) != (current.Delivery == nil) || before.Delivery != nil &&
		!reflect.DeepEqual(before.Delivery.briefRepositoryScope, current.Delivery.briefRepositoryScope) {
		return genhighbay.MakeConflict(errors.New("the owner changed this request's repository scope; open the brief again"))
	}
	if current.Delivery != nil && snapshot.madeFrom != nil {
		if err := snapshot.permission.checkCommit(*current.Delivery, work, snapshot.madeFrom.projectCommit()); err != nil {
			return err
		}
	}
	basis := revisionReferences(precedingChangeRevisions(snapshot.revisions, current.ChangeID))
	if err := c.checkProposedPrograms(current, basis, snapshot); err != nil {
		return err
	}
	return checkBriefSourcePrivacy(current, authored)
}

// checkCommit admits a proposal whose draft was made from the commit saved by
// the request's Start, or from the later commit its permission accepted. The
// caller holds the card lock through the proposal write.
func (permission proposalPermission) checkCommit(
	delivery briefDelivery, work architectureBriefWork, commit string,
) error {
	if commit == string(delivery.Commit) ||
		commit == permission.laterCommit && proposalMayFollowProject(delivery, work) {
		return nil
	}
	return olderProposalCommit()
}

// proposalMayFollowProject reports whether a request may use a commit after its
// Start. A plan, a migration and a separate drawing review keep the exact commit.
func proposalMayFollowProject(delivery briefDelivery, work architectureBriefWork) bool {
	return work.state == architectureBriefOrdinary && !delivery.Planning &&
		delivery.Migration == nil && delivery.DesignTarget != nil
}

// olderProposalCommit asks the Architect to move the draft to the current commit.
func olderProposalCommit() error {
	return genhighbay.MakeUnprocessable(errors.New("the design draft used an older repository commit; update the draft and refresh the Story before proposing"))
}

// checkLaterProposalCommit admits a draft made after the commit its Start saved.
// Once a project's first merge ends setup, nothing moves that saved commit, so
// an ordinary request may use the project's current commit when it descends
// from the saved one in the same folder and module. During setup it keeps the
// exact commit. It reads Git, so the caller must not hold the card lock.
func (c *ControlPlane) checkLaterProposalCommit(
	ctx context.Context, delivery briefDelivery, work architectureBriefWork, commit string,
) error {
	older := olderProposalCommit()
	if !proposalMayFollowProject(delivery, work) {
		return older
	}
	c.mu.RLock()
	established, err := c.firstUseEnded(ctx)
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	if !established {
		return older
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	target := *delivery.DesignTarget
	root, err := openSavedAdoptionRoot(target)
	if err != nil {
		return err
	}
	repo, prefix, head, err := currentProjectCommit(ctx, target.Directory)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	if head == "" || commit != head {
		return older
	}
	contained, err := savedCommitInHistory(ctx, repo, string(delivery.Commit), commit)
	if err != nil {
		return err
	}
	if !contained {
		return genhighbay.MakeUnprocessable(errors.New("the project's current commit does not contain the commit this request started from. Ask the owner to switch back to a branch that contains it, then update the draft and refresh the Story"))
	}
	module, err := studioSourceModule(ctx, repo, head, prefix+"go.mod")
	if err != nil {
		return err
	}
	if module == "" {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"this request started in the Go module %s, and the project's current commit has no readable go.mod there. Ask the owner to restore that module", target.Module,
		))
	}
	if module != target.Module {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"this request started in the Go module %s, and the project's current commit declares %s. Ask the owner to restore that module", target.Module, module,
		))
	}
	return nil
}

// checkRevisedProposalBrief checks the saved program choice and private source references.
// A revision that adopts the program its own request chose uses the project
// commit a first proposal could use.
// The caller holds the card lock through the proposal write.
func (c *ControlPlane) checkRevisedProposalBrief(
	work architectureBriefWork, owner, changeID string, basis []*genhighbay.ChangeRevision,
	snapshot refreshedSnapshot, authored map[string]string,
) error {
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return err
	}
	if !found || brief.Owner != owner {
		return genhighbay.MakeNotFound(errors.New("this change's saved brief is unavailable"))
	}
	if snapshot.madeFrom != nil && adoptsSelectedProgram(brief, snapshot.systemEval) {
		if err := snapshot.permission.checkCommit(*brief.Delivery, work, snapshot.madeFrom.projectCommit()); err != nil {
			return err
		}
	}
	if err := c.checkProposedPrograms(brief, basis, snapshot); err != nil {
		return err
	}
	return checkBriefSourcePrivacy(brief, authored)
}

// checkBriefSourcePrivacy compares evaluated Markdown with private source references.
func checkBriefSourcePrivacy(brief briefRecord, authored map[string]string) error {
	if brief.Outcomes == nil {
		return nil
	}
	var files []string
	for file := range authored {
		if strings.HasSuffix(file, ".md") {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return nil
	}
	slices.Sort(files)
	for _, source := range brief.Outcomes.Direction.SourceReads {
		if !designdoc.IsLocalReference(".", source.Locator) {
			continue
		}
		for _, file := range files {
			if strings.Contains(authored[file], source.Locator) {
				return genhighbay.MakeUnprocessable(fmt.Errorf(
					"%s includes a private source reference from the brief. Describe what the source establishes and keep its private reference with the brief", file,
				))
			}
		}
	}
	return nil
}

// sendInitialBriefNotice tells the Architect about a newly saved browser brief.
// An equivalent delivery can satisfy this first notice.
func (c *ControlPlane) sendInitialBriefNotice(ctx context.Context, brief briefRecord) error {
	reading, err := c.briefNoticeAdoption(ctx, brief)
	if err != nil {
		return err
	}
	return c.deliverBriefWhenReady(ctx, brief, reading.adoption, false)
}

// briefNoticeAdoption authorizes delivery for the project team and reads the
// workspace step. Migration delivery checks its own saved checkout instead.
func (c *ControlPlane) briefNoticeAdoption(
	ctx context.Context, brief briefRecord,
) (adoptionReading, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return adoptionReading{}, err
	}
	if brief.Delivery != nil && brief.Delivery.Migration != nil {
		return adoptionReading{}, nil
	}
	return c.readWorkspaceAdoption(ctx)
}

// deliverBriefWhenReady validates setup and delivers a brief without a
// repository delivery record. A repository notice is sent only by its claim.
func (c *ControlPlane) deliverBriefWhenReady(
	ctx context.Context, brief briefRecord, adoption *genhighbay.WorkspaceAdoption, freshDelivery bool,
) error {
	if err := requireBriefAdoption(brief, adoption); err != nil {
		if brief.Delivery != nil && (brief.Delivery.State == "sent" || brief.Delivery.State == "sending") {
			return nil
		}
		return err
	}
	if brief.Delivery != nil {
		return nil
	}
	return c.notifyArchitect(ctx, ArchitectNotice{
		Task: ArchitectTask{Kind: ArchitectBrief, ChangeID: brief.ChangeID}, FreshDelivery: freshDelivery,
	})
}

// retryNoLongerOffered refuses the owner's send of a first notice Highbay
// could not confirm when the request's actions no longer offer its Retry and
// the checkout names no other step, as on a branch with no commit or once
// first use ended. Highbay sent nothing; the request's page shows what it
// offers instead.
func retryNoLongerOffered() error {
	return genhighbay.MakeUnprocessable(errors.New("Highbay sent nothing: this request no longer offers Retry. " +
		"The project owner can reopen this request and choose how to continue."))
}

// notifyArchitect sends a saved request or migration task after its caller
// authorizes delivery. It tells the owner how to recover if the Architect's
// client policy blocks the notice.
func (c *ControlPlane) notifyArchitect(ctx context.Context, notice ArchitectNotice) error {
	task := notice.Task
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.wake_architect",
		trace.WithAttributes(attribute.String("highbay.change_id", task.ChangeID),
			attribute.String("highbay.architect_task", string(task.Kind))))
	defer span.End()
	if err := c.team.Service.WakeArchitect(ctx, notice); err != nil {
		var refusal *TeamPolicyRefusal
		if errors.As(err, &refusal) {
			err = genhighbay.MakeUnprocessable(errors.New(refusal.Step("then send it to the Architect again.")))
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "wake Architect")
		return err
	}
	return nil
}

// submittedBriefResponse answers with the action the workspace allows now,
// reading the checkout for it: a replayed submission, a saved request's
// start, or a later read of the request can come long after it was accepted.
func (c *ControlPlane) submittedBriefResponse(ctx context.Context, brief briefRecord) *genhighbay.SubmittedBrief {
	return c.briefResponse(ctx, brief, func() (adoptionReading, error) {
		return c.readWorkspaceAdoption(ctx)
	})
}

// briefResponse keeps the accepted request readable even if workspace
// readiness cannot be observed. readiness yields the readiness its action
// reflects, and runs only when that action depends on it. A Change Card
// closes the brief's actions except the Start its Work row also offers
// (cardOffersStart).
func (c *ControlPlane) briefResponse(
	ctx context.Context, brief briefRecord, readiness func() (adoptionReading, error),
) *genhighbay.SubmittedBrief {
	actions := &genhighbay.BriefActions{Notice: "none"}
	work, proposed, err := c.readArchitectureBriefWork(brief)
	// A card Highbay cannot read claims neither a read, a recheck nor a proposal.
	stage := genhighbay.ChangeStage("brief_saved")
	if err == nil {
		stage = brief.changeStage(proposed)
	}
	var reading adoptionReading
	if err == nil && work.requireOpen() == nil {
		var migration *genhighbay.RepositoryMigration
		if !proposed && briefNeedsMigration(brief) {
			migration, err = c.readRepositoryMigrationProgress(ctx, migrationChangeID(brief))
		}
		if err == nil && work.state != architectureBriefRefresh &&
			(migration == nil || migration.State == "waiting_for_baseline") {
			reading, err = readiness()
		}
		if err == nil {
			var current *genhighbay.BriefActions
			current, err = c.architectureAwareBriefActions(ctx, brief, work, proposed, reading, migration)
			if err == nil {
				actions = current
			}
		}
	}
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
	files := make([]*genhighbay.BriefAttachmentInfo, 0, len(brief.Attachments))
	for _, attachment := range brief.Attachments {
		files = append(files, &genhighbay.BriefAttachmentInfo{
			Name: attachment.Name, MediaType: attachment.MediaType, SizeBytes: attachment.SizeBytes,
		})
	}
	result := &genhighbay.SubmittedBrief{
		ChangeID: brief.ChangeID, Brief: brief.Brief, Attachments: files,
		SubmittedAt: brief.SubmittedAt.Format(time.RFC3339Nano), ArchitectReadAt: formatBriefRead(brief),
		Outcomes: brief.Outcomes, Delivery: brief.deliveryResult(), Actions: actions, State: stage,
	}
	if actions.Start && reading.established && brief.startsEstablished() {
		// A request saved before the project's first merge shows what its
		// Start sends now that the first-use reading no longer applies.
		result.ScopeRecheck, err = c.readSavedScopeRecheck(ctx, brief)
		if err != nil {
			trace.SpanFromContext(ctx).RecordError(err)
			result.Actions = &genhighbay.BriefActions{Notice: "none"}
		}
	}
	return result
}

// changeStage is the one derivation of where a saved change stands, shared by
// its Work row and its request page: a proposal once the change has a
// proposed Change Card, a recheck while its saved direction waits to be
// recorded on the request's commit, reading once the Architect opened the
// request at its current scope, and otherwise brief_saved.
func (brief briefRecord) changeStage(proposed bool) genhighbay.ChangeStage {
	switch {
	case proposed:
		return "proposal"
	case brief.needsRecheck(false):
		return "recheck"
	case brief.ArchitectReadAt != nil:
		return "reading"
	}
	return "brief_saved"
}

// formatBriefRead gives the renderer an observed time only after the Architect opens the brief.
func formatBriefRead(brief briefRecord) *string {
	if brief.ArchitectReadAt == nil {
		return nil
	}
	value := brief.ArchitectReadAt.Format(time.RFC3339Nano)
	return &value
}
