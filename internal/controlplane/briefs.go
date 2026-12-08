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
	brief, created, err := c.acceptBrowserBrief(ctx, principal.ID, changeID, key, p, nil, nil)
	if err != nil {
		return nil, err
	}
	if created && c.team.Service != nil {
		if err := c.wakeArchitect(ctx, brief.ChangeID); err != nil {
			trace.SpanFromContext(ctx).AddEvent("brief_saved_wake_failed")
		}
	}
	return submittedBrief(brief), nil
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
		result.Submission.SetSaved(submittedBrief(brief))
	} else {
		result.Submission.SetUnsubmitted(&genhighbay.UnsubmittedBrief{})
	}
	return &result, nil
}

// ReadSubmittedBrief returns the saved words and metadata without recording an Architect read.
func (c *ControlPlane) ReadSubmittedBrief(ctx context.Context, p *genhighbay.ReadSubmittedBriefPayload) (
	*genhighbay.SubmittedBrief, error,
) {
	brief, err := c.readOwnedBrief(ctx, p.ChangeID)
	if err != nil {
		return nil, err
	}
	return submittedBrief(brief), nil
}

// SendBriefToArchitect wakes an Architect for an existing change, without resubmitting it.
func (c *ControlPlane) SendBriefToArchitect(
	ctx context.Context, p *genhighbay.SendBriefToArchitectPayload,
) error {
	brief, err := c.readOwnedBrief(ctx, p.ChangeID)
	if err != nil {
		return err
	}
	if brief.Delivery != nil {
		if brief.Delivery.State == "sent" || brief.Delivery.State == "sending" {
			return nil
		}
		adoption, err := c.readWorkspaceAdoption(ctx)
		if err != nil {
			return err
		}
		if !adoptionReady(adoption) {
			return adoptionNotReady()
		}
		return c.deliverRepositoryBrief(ctx, brief.ChangeID, adoption, true)
	}
	return c.wakeArchitect(ctx, brief.ChangeID)
}

// BeginChange accepts a new brief given to the Architect in the user's coding session.
func (c *ControlPlane) BeginChange(ctx context.Context, p *genhighbay.BeginChangePayload) (
	*genhighbay.BegunChange, error,
) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.CallerID == "" || principal.Kind != CallerGuide {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect session is required"))
	}
	adoption, err := c.readWorkspaceAdoption(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// The authenticated session and exact normalized request narrow the replay check
	// to this request's previous identities. Unrelated changes are never inspected.
	request := fmt.Sprintf("%q %q", principal.CallerID, strings.TrimSpace(p.Brief))
	for ordinal := 0; ; ordinal++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		changeID := briefIdentity(principal.ID, "architect", request, ordinal)
		existing, found, err := c.cards.loadBrief(changeID)
		if err != nil {
			return nil, err
		}
		if found {
			if existing.Owner != principal.ID {
				return nil, errors.New("saved brief belongs to another owner")
			}
			_, proposed, err := c.cards.load(changeID)
			if err != nil {
				return nil, err
			}
			if proposed {
				continue
			}
			return &genhighbay.BegunChange{ChangeID: changeID, Adoption: adoption}, nil
		}
		brief := briefRecord{
			ChangeID: changeID, Owner: principal.ID, SubmissionKey: changeID,
			Brief: p.Brief, Attachments: []briefAttachment{}, SubmittedAt: time.Now().UTC(),
		}
		if err := c.cards.saveBrief(brief, nil); err != nil {
			return nil, err
		}
		return &genhighbay.BegunChange{ChangeID: changeID, Adoption: adoption}, nil
	}
}

// GetBrief returns the change owner's original inputs to the Architect or
// Skeptic. Only the Architect's first read advances the browser's delivery state.
func (c *ControlPlane) GetBrief(ctx context.Context, p *genhighbay.GetBriefPayload) (
	*genhighbay.ArchitectBrief, error,
) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || (principal.Kind != CallerGuide && principal.Kind != CallerSkeptic) {
		return nil, genhighbay.MakeForbidden(errors.New("an authenticated Architect or Skeptic session is required"))
	}
	var adoption *genhighbay.WorkspaceAdoption
	if principal.Kind == CallerGuide && principal.ID == c.team.Owner {
		var err error
		adoption, err = c.readWorkspaceAdoption(ctx)
		if err != nil {
			return nil, err
		}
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
	var outcomes *genhighbay.BriefOutcomes
	if principal.Kind == CallerGuide {
		outcomes = brief.Outcomes
		if brief.ArchitectReadAt == nil && adoptionReady(adoption) {
			readAt := time.Now().UTC()
			brief.ArchitectReadAt = &readAt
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
		ChangeID: brief.ChangeID, Brief: brief.Brief, Attachments: files, Outcomes: outcomes, Adoption: adoption,
	}, nil
}

// RecordBriefOutcomes lets the Architect publish a correctable plan for the brief.
// A revision mismatch or an existing proposal refuses a change to the saved plan.
func (c *ControlPlane) RecordBriefOutcomes(
	ctx context.Context, p *genhighbay.RecordBriefOutcomesPayload,
) (*genhighbay.BriefOutcomes, error) {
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
	var revision int64
	if saved := brief.Outcomes; saved != nil {
		if saved.Direction.SystemScope == p.Direction.SystemScope &&
			slices.Equal(saved.Direction.Outcomes, p.Direction.Outcomes) &&
			slices.EqualFunc(saved.Direction.SourceReads, p.Direction.SourceReads, func(a, b *genhighbay.BriefSourceRead) bool {
				return reflect.DeepEqual(a, b)
			}) {
			return saved, nil
		}
		revision = saved.Revision
	}
	if p.PreviousRevision != revision {
		return nil, genhighbay.MakeConflict(errors.New("the brief has newer outcomes; reopen it with get_brief"))
	}
	_, hasProposal, err := c.cards.load(p.ChangeID)
	if err != nil {
		return nil, err
	}
	if hasProposal {
		return nil, genhighbay.MakeConflict(errors.New("the brief already has a proposal; use revise_change"))
	}
	brief.Outcomes = &genhighbay.BriefOutcomes{Revision: revision + 1, Direction: p.Direction}
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return nil, err
	}
	return brief.Outcomes, nil
}

// acceptBrowserBrief validates a replay against the immutable request under the store lock.
func (c *ControlPlane) acceptBrowserBrief(
	ctx context.Context, owner, changeID, key string, p *genhighbay.SubmitBriefPayload,
	delivery *genhighbay.BriefDelivery, admit func() error,
) (briefRecord, bool, error) {
	attachments := briefAttachmentInfo(p.Attachments)
	choices := make(map[string]*genhighbay.RoleAgentChoice, 2)
	if p.ArchitectChoice != nil {
		choices["guide"] = p.ArchitectChoice
	}
	if p.SkepticChoice != nil {
		choices["skeptic"] = p.SkepticChoice
	}
	saveChoices := c.prepareAgentChoices(ctx, choices)
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if found {
		if brief.Owner != owner || brief.SubmissionKey != key || brief.Brief != p.Brief ||
			!slices.Equal(brief.Attachments, attachments) || !sameDeliveryCommit(brief.Delivery, delivery) {
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this submission key already saved different input"))
		}
		return brief, false, nil
	}
	if admit != nil {
		if err := admit(); err != nil {
			return briefRecord{}, false, err
		}
	}
	brief = briefRecord{
		ChangeID: changeID, Owner: owner, SubmissionKey: key,
		Brief: p.Brief, Attachments: attachments, SubmittedAt: time.Now().UTC(),
		Delivery: delivery,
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
	return brief, true, nil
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

// checkProposalSourcePrivacy compares evaluated Markdown with the current private brief.
// The caller holds the card lock through the proposal write so a concurrent report
// cannot change the source references between this check and that write.
func (c *ControlPlane) checkProposalSourcePrivacy(changeID string, authored map[string]string) error {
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
	brief, _, err := c.cards.loadBrief(changeID)
	if err != nil || brief.Outcomes == nil {
		return err
	}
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

// wakeArchitect records delivery separately from the already committed brief.
func (c *ControlPlane) wakeArchitect(ctx context.Context, changeID string) error {
	if _, err := c.ownedTeam(ctx); err != nil {
		return err
	}
	adoption, err := c.readWorkspaceAdoption(ctx)
	if err != nil {
		return err
	}
	if !adoptionReady(adoption) {
		return adoptionNotReady()
	}
	return c.notifyArchitect(ctx, changeID, adoption)
}

// notifyArchitect passes the saved brief ID to the team after the caller authorizes its delivery.
func (c *ControlPlane) notifyArchitect(
	ctx context.Context, changeID string, adoption *genhighbay.WorkspaceAdoption,
) error {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.wake_architect",
		trace.WithAttributes(attribute.String("highbay.change_id", changeID)))
	defer span.End()
	if err := c.team.Service.WakeArchitect(ctx, changeID, adoption); err != nil {
		var refusal *TeamPolicyRefusal
		if errors.As(err, &refusal) {
			err = genhighbay.MakeUnprocessable(errors.New(refusal.Step("then send the brief to the Architect again.")))
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "wake Architect")
		return err
	}
	return nil
}

// submittedBrief returns the same accepted snapshot for submission, replay, and browser reads.
func submittedBrief(brief briefRecord) *genhighbay.SubmittedBrief {
	files := make([]*genhighbay.BriefAttachmentInfo, 0, len(brief.Attachments))
	for _, attachment := range brief.Attachments {
		files = append(files, &genhighbay.BriefAttachmentInfo{
			Name: attachment.Name, MediaType: attachment.MediaType, SizeBytes: attachment.SizeBytes,
		})
	}
	return &genhighbay.SubmittedBrief{
		ChangeID: brief.ChangeID, Brief: brief.Brief, Attachments: files,
		SubmittedAt: brief.SubmittedAt.Format(time.RFC3339Nano), ArchitectReadAt: formatBriefRead(brief),
		Outcomes: brief.Outcomes, Delivery: brief.Delivery,
	}
}

// formatBriefRead gives the renderer an observed time only after the Architect opens the brief.
func formatBriefRead(brief briefRecord) *string {
	if brief.ArchitectReadAt == nil {
		return nil
	}
	value := brief.ArchitectReadAt.Format(time.RFC3339Nano)
	return &value
}
