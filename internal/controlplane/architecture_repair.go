// This file owns the person's choice to repair starting architecture before
// returning to the same feature proposal.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// savedArchitectureRepair ties one accepted repair to the feature revision,
// starting checkout, and eventual commit on which the feature can be revised.
type savedArchitectureRepair struct {
	// ChangeID is the separately reviewable repair request.
	ChangeID string `json:"change_id"`
	// ProposalRevision binds the choice to the feature the person reviewed.
	ProposalRevision string `json:"proposal_revision"`
	// StartingCommit is the exact committed design the original offer read.
	StartingCommit genhighbay.RepositoryCommit `json:"starting_commit"`
	// Branch is the owner's local branch as Git displays it.
	Branch string `json:"branch"`
	// AcceptedAt orders the repair with other saved requests.
	AcceptedAt time.Time `json:"accepted_at"`
	// Abandoned revokes the unlanded drawing review and its draft.
	Abandoned bool `json:"abandoned,omitempty"`
	// Refresh records the owner's authorization to revise the existing
	// feature at a specific checkout after the review is settled.
	Refresh *drawingReviewFeatureScope `json:"feature_refresh,omitempty"`
}

// drawingReviewFeatureScope is the last continuation the feature owner accepted.
type drawingReviewFeatureScope struct {
	// Branch and Commit name the exact checkout for the Architect's new proposal.
	Branch string                      `json:"branch"`
	Commit genhighbay.RepositoryCommit `json:"commit"`
	// Version identifies the distinct action that authorized this scope.
	Version string `json:"version"`
	// BriefScopeRevision will match the original brief when the authorized
	// scope has also been saved there and can begin work.
	BriefScopeRevision int64 `json:"brief_scope_revision"`
}

// architectureRepairOffer classifies the starting evidence for a proposal.
type architectureRepairOffer uint8

const (
	architectureRepairUnavailableOffer architectureRepairOffer = iota
	architectureRepairNeedsFlow
	architectureRepairAvailable
)

// StartArchitectureRepair accepts the repair ID offered to the project owner
// before notifying the Architect. It returns the same repair while the
// proposal still holds it and refuses an offer that is no longer current.
func (c *ControlPlane) StartArchitectureRepair(
	ctx context.Context, p *genhighbay.StartArchitectureRepairPayload,
) (*genhighbay.ArchitectureRepairChange, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	brief, err := c.acceptArchitectureRepair(ctx, principal, p)
	if err != nil {
		return nil, err
	}
	if brief.ChangeID != "" {
		c.deliverArchitectureBrief(brief)
	}
	return &genhighbay.ArchitectureRepairChange{ChangeID: p.RepairChangeID}, nil
}

// AbandonArchitectureRepair returns the feature to its original proposal
// choice before a repair lands. An accepted build owns its own removal step.
func (c *ControlPlane) AbandonArchitectureRepair(
	ctx context.Context, p *genhighbay.ArchitectureRepairReference,
) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	principal, _ := PrincipalFromContext(ctx)
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	record, repair, err := c.ownedArchitectureRepair(principal, p)
	if err != nil || repair.Abandoned {
		return err
	}
	if !record.holdsFeatureFor(repair) {
		return genhighbay.MakeConflict(errors.New("This proposal no longer waits for that drawing review. Reopen the current feature."))
	}
	progress, err := c.drawingReviewStatus(ctx, record, *repair)
	if err != nil {
		return architectureRepairUnavailable()
	}
	switch progress.choice.Kind() {
	case genhighbay.SeparateArchitectureRepairKindWaiting:
		waiting, _ := progress.choice.AsWaiting()
		if waiting.InOpenBuild {
			return genhighbay.MakeConflict(errors.New("Take the drawing review out of the open Build before abandoning it."))
		}
	case genhighbay.SeparateArchitectureRepairKindCheckoutChanged:
		moved, _ := progress.choice.AsCheckoutChanged()
		if moved.InOpenBuild {
			return genhighbay.MakeConflict(errors.New("Take the drawing review out of the open Build before abandoning it."))
		}
	case genhighbay.SeparateArchitectureRepairKindMergePending:
		return genhighbay.MakeConflict(errors.New("Open the drawing review to finish or resolve its merge."))
	default:
		return genhighbay.MakeConflict(errors.New("The drawing review has landed. Open the original feature to continue its proposal."))
	}
	repair.Abandoned = true
	if err := c.cards.save(record); err != nil {
		return architectureRepairUnavailable()
	}
	c.retireDrawingReviewRefresh(repair.ChangeID)
	return nil
}

// ContinueAfterArchitectureRepair authorizes a fresh proposal for the same
// feature on the current checkout shown after its drawing review. It leaves
// the prior proposal readable until the Architect saves the new one.
func (c *ControlPlane) ContinueAfterArchitectureRepair(
	ctx context.Context, p *genhighbay.ContinueAfterArchitectureRepairPayload,
) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	principal, _ := PrincipalFromContext(ctx)
	brief, err := c.continueArchitectureRepair(ctx, principal, p)
	if err == nil && brief.ChangeID != "" {
		c.deliverArchitectureBrief(brief)
	}
	return err
}

// validateArchitectureRepairs checks identities and transitions at the card
// storage boundary. A lost response never needs a new repair identity.
func validateArchitectureRepairs(repairs []savedArchitectureRepair) error {
	seen := make(map[string]struct{}, len(repairs))
	for _, repair := range repairs {
		if repair.ChangeID == "" || repair.ProposalRevision == "" || repair.Branch == "" || repair.AcceptedAt.IsZero() ||
			!commitIDPattern.MatchString(string(repair.StartingCommit)) {
			return errors.New("a repair lacks its accepted proposal, branch, or commit")
		}
		if refresh := repair.Refresh; refresh != nil &&
			(refresh.Branch == "" || !commitIDPattern.MatchString(string(refresh.Commit)) ||
				refresh.Version == "" || refresh.BriefScopeRevision <= 0) {
			return errors.New("the feature refresh lacks its authorized branch, commit, or action version")
		}
		if _, found := seen[repair.ChangeID]; found {
			return errors.New("a repair identity occurs more than once")
		}
		seen[repair.ChangeID] = struct{}{}
	}
	return nil
}

// acceptArchitectureRepair checks the owner's exact repair offer under the
// card lock before saving a brief. The brief stays inert until the feature
// names it, so retrying the same offer can finish an interrupted save.
func (c *ControlPlane) acceptArchitectureRepair(
	ctx context.Context, principal Principal, p *genhighbay.StartArchitectureRepairPayload,
) (briefRecord, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return briefRecord{}, err
	}
	if prior := record.architectureRepair(p.RepairChangeID); prior != nil {
		if prior.ProposalRevision != p.RequestRevision || prior.StartingCommit != p.ExpectedCommit {
			return briefRecord{}, genhighbay.MakeConflict(errors.New("This drawing review belongs to different architecture evidence. Reopen the current feature proposal."))
		}
		if !record.holdsFeatureFor(prior) {
			return briefRecord{}, genhighbay.MakeConflict(errors.New("This drawing review is closed. Reopen the current feature proposal."))
		}
		if prior.Refresh != nil {
			return briefRecord{}, nil
		}
		if _, err := c.requireArchitectureRepairCheckout(
			ctx, record.latest().architectureReview.Target, prior.Branch, prior.StartingCommit,
		); err != nil {
			return briefRecord{}, err
		}
		return c.saveArchitectureRepairBrief(record, *prior)
	}
	latest := record.latest()
	if latest.card.RequestRevision != p.RequestRevision || latest.card.Status != StatusNeedsConfirmation ||
		record.agreedRevision() != "" || record.activeArchitectureRepair() != nil {
		return briefRecord{}, genhighbay.MakeConflict(errors.New("Reopen the current feature proposal before choosing a drawing review."))
	}
	review := latest.architectureReview
	offer, branch, err := c.currentArchitectureRepairOffer(ctx, record, latest)
	if err != nil {
		return briefRecord{}, err
	}
	available, ok := offer.AsAvailable()
	if !ok {
		switch offer.Kind() {
		case genhighbay.SeparateArchitectureRepairKindNeedsFinishedFlow:
			return briefRecord{}, genhighbay.MakeUnprocessable(errors.New("The starting design has no finished Flow to verify. Include the drawings with a feature that supplies one."))
		case genhighbay.SeparateArchitectureRepairKindStartingCheckoutChanged:
			return briefRecord{}, architectureRepairCheckoutChanged()
		case genhighbay.SeparateArchitectureRepairKindBlocked:
			blocked, _ := offer.AsBlocked()
			return briefRecord{}, refuseDrawingReviewPrerequisite(blocked.Reason)
		default:
			return briefRecord{}, genhighbay.MakeUnprocessable(errors.New("This proposal does not offer a separate drawing review."))
		}
	}
	if review.Target.Commit != p.ExpectedCommit {
		return briefRecord{}, genhighbay.MakeConflict(errors.New("The proposal's starting commit changed. Reopen its architecture evidence."))
	}
	id := available.RepairChangeID
	if p.RepairChangeID != id {
		return briefRecord{}, genhighbay.MakeConflict(errors.New("This drawing review is no longer offered. Reopen the current feature proposal."))
	}
	if _, err := c.requireArchitectureRepairCheckout(ctx, review.Target, branch, p.ExpectedCommit); err != nil {
		return briefRecord{}, err
	}
	repair := savedArchitectureRepair{
		ChangeID: id, ProposalRevision: p.RequestRevision, StartingCommit: p.ExpectedCommit,
		Branch: branch, AcceptedAt: time.Now().UTC(),
	}
	brief, err := c.saveArchitectureRepairBrief(record, repair)
	if err != nil {
		return briefRecord{}, err
	}
	repair.AcceptedAt = brief.SubmittedAt
	record.architectureRepairs = append(record.architectureRepairs, repair)
	if err := c.cards.save(record); err != nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	return brief, nil
}

// saveArchitectureRepairBrief puts the accepted repair through the existing
// request owner and notice, without copying any of the feature's words.
func (c *ControlPlane) saveArchitectureRepairBrief(record storedChangeCard, repair savedArchitectureRepair) (briefRecord, error) {
	original, err := c.cards.originalBrief(record)
	if err != nil || original.Delivery == nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	target := record.latest().architectureReview.Target
	// The drawing review inherits the checkout and service. Discover's import
	// decision stays on the original request that the person started.
	scope := briefRepositoryScope{Commit: repair.StartingCommit, Service: original.Delivery.Service}
	existing, found, err := c.cards.loadBrief(repair.ChangeID)
	if err != nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	if found {
		if existing.Owner != record.owner || existing.ArchitectureRepairFor != record.card.ChangeID ||
			existing.Delivery == nil || existing.Delivery.DesignTarget == nil ||
			!c.sameAdoptionTarget(*existing.Delivery.DesignTarget, target) ||
			!reflect.DeepEqual(existing.Delivery.briefRepositoryScope, scope) {
			return briefRecord{}, genhighbay.MakeConflict(errors.New("This submission already selected different architecture evidence."))
		}
		return existing, nil
	}
	delivery := &briefDelivery{
		briefRepositoryScope: scope,
		DesignTarget:         &target, State: "queued",
	}
	brief := briefRecord{
		ChangeID: repair.ChangeID, Owner: record.owner, SubmissionKey: repair.ChangeID, ArchitectureRepairFor: record.card.ChangeID,
		Brief:       "Review the existing architecture drawings. Show the committed systems, services, and connections that the feature's architecture evidence found missing. Preserve the existing interactions and behavior.",
		Attachments: []briefAttachment{}, SubmittedAt: repair.AcceptedAt, Delivery: delivery,
	}
	if err := c.cards.saveBrief(brief, nil); err != nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	return brief, nil
}

// continueArchitectureRepair rechecks the exact continuation shown with the
// feature and its checkout. It preserves the submitted request and its
// original import review. The refreshed proposal requires its own review.
func (c *ControlPlane) continueArchitectureRepair(
	ctx context.Context, principal Principal, p *genhighbay.ContinueAfterArchitectureRepairPayload,
) (briefRecord, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	ref := &genhighbay.ArchitectureRepairReference{
		ChangeID: p.ChangeID, RequestRevision: p.RequestRevision, RepairChangeID: p.RepairChangeID,
	}
	record, repair, err := c.ownedArchitectureRepair(principal, ref)
	if err != nil {
		return briefRecord{}, err
	}
	repeat := repair.Refresh != nil && repair.Refresh.Branch == p.Branch &&
		repair.Refresh.Commit == p.Commit && repair.Refresh.Version == p.ContinuationVersion
	if current := record.drawingReviewForProposal(); current == nil || current.ChangeID != repair.ChangeID {
		if repeat {
			return briefRecord{}, nil
		}
		return briefRecord{}, genhighbay.MakeConflict(errors.New("This proposal no longer offers that drawing review action. Reopen the current feature."))
	}
	progress, err := c.drawingReviewStatus(ctx, record, *repair)
	if err != nil {
		otel.Handle(err)
		return briefRecord{}, architectureRepairUnavailable()
	}
	if progress.choice.Kind() == genhighbay.SeparateArchitectureRepairKindRevisingFeature && repeat {
		return c.cards.originalBrief(record)
	}
	if progress.version == "" || progress.version != p.ContinuationVersion ||
		progress.branch != p.Branch || progress.target.Commit != p.Commit {
		return briefRecord{}, genhighbay.MakeConflict(errors.New("The drawing review action or checkout changed. Reopen the feature to see how to continue."))
	}
	observed, err := c.requireArchitectureRepairCheckout(ctx, progress.target, p.Branch, p.Commit)
	if err != nil {
		return briefRecord{}, err
	}
	brief, err := c.cards.originalBrief(record)
	if err != nil || brief.Delivery == nil || brief.Delivery.DesignTarget == nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	delivery := brief.Delivery
	if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
		prior := delivery.briefRepositoryScope
		brief.OriginalSubmission = &briefSubmissionScope{Scope: &prior}
	}
	delivery.Commit, delivery.DesignTarget = p.Commit, &observed
	delivery.State, delivery.Resume = "sent", "owed"
	brief.ArchitectReadAt = nil
	brief.noteScopeChanged()
	// Save the authorization before replacing the brief. An incomplete brief
	// still waits for the owner's Continue and may not send work for either scope.
	repair.Refresh = &drawingReviewFeatureScope{
		Branch: p.Branch, Commit: p.Commit, Version: p.ContinuationVersion, BriefScopeRevision: brief.ScopeRevision,
	}
	if err := c.cards.save(record); err != nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return briefRecord{}, architectureRepairUnavailable()
	}
	return brief, nil
}

// ownedArchitectureRepair resolves only the repair the current owner names.
// The caller holds the card lock.
func (c *ControlPlane) ownedArchitectureRepair(
	principal Principal, ref *genhighbay.ArchitectureRepairReference,
) (storedChangeCard, *savedArchitectureRepair, error) {
	record, err := c.ownedCard(principal, ref.ChangeID)
	if err != nil {
		return storedChangeCard{}, nil, err
	}
	repair := record.architectureRepair(ref.RepairChangeID)
	if repair == nil {
		return storedChangeCard{}, nil, genhighbay.MakeNotFound(errors.New("This feature has no separate drawing review with that identity."))
	}
	if repair.ProposalRevision != ref.RequestRevision {
		return storedChangeCard{}, nil, genhighbay.MakeConflict(errors.New("Reopen the proposal that authorized this drawing review."))
	}
	return record, repair, nil
}

// requireArchitectureRepairCheckout matches the module, local branch, and
// commit the person chose just before saving permission to work there.
func (c *ControlPlane) requireArchitectureRepairCheckout(
	ctx context.Context, original adoptionTarget, branch string, commit genhighbay.RepositoryCommit,
) (adoptionTarget, error) {
	root, err := c.openBoundAdoptionRoot(original)
	if err != nil {
		return adoptionTarget{}, architectureRepairCheckoutChanged()
	}
	err = checkArchitectureRepairRef(ctx, original.Directory, branch, commit)
	if err := errors.Join(err, root.Close()); err != nil {
		return adoptionTarget{}, architectureRepairCheckoutChanged()
	}
	original.Commit = commit
	return original, nil
}

// checkArchitectureRepairRef reads the local branch and exact commit in the
// workspace. The caller owns its verified physical directory.
func checkArchitectureRepairRef(ctx context.Context, directory, branch string, commit genhighbay.RepositoryCommit) error {
	actual, err := architectureRepairBranch(ctx, directory, commit)
	if err != nil {
		return err
	}
	if actual != branch {
		return architectureRepairCheckoutChanged()
	}
	return nil
}

// architectureRepairBranch names the local branch at the exact reviewed
// commit. A detached HEAD, different commit, or unreadable checkout cannot
// authorize a repair.
func architectureRepairBranch(ctx context.Context, directory string, commit genhighbay.RepositoryCommit) (string, error) {
	repo, _, head, err := currentProjectCommit(ctx, directory)
	if err != nil {
		return "", err
	}
	if head != string(commit) {
		return "", architectureRepairCheckoutChanged()
	}
	ref, err := existingStarterBranch(ctx, repo)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(ref, "refs/heads/"), nil
}

// currentArchitectureRepairOffer reads the exact saved proposal, its saved
// Start and the named branch that can accept a separate repair. The owner can
// still open the committed evidence while this checkout is elsewhere.
// The caller holds the card lock.
func (c *ControlPlane) currentArchitectureRepairOffer(
	ctx context.Context, record storedChangeCard, revision storedRevision,
) (genhighbay.SeparateArchitectureRepair, string, error) {
	unavailable := genhighbay.NewSeparateArchitectureRepairUnavailable(&genhighbay.NoSeparateArchitectureRepair{})
	if revision.card.Status != StatusNeedsConfirmation || record.agreedRevision() != "" ||
		record.activeArchitectureRepair() != nil || !revision.architectureReview.offersSeparateRepair() {
		return unavailable, "", nil
	}
	established, err := c.firstUseEnded(ctx)
	if err != nil {
		return unavailable, "", architectureRepairUnavailable()
	}
	if established {
		return unavailable, "", nil
	}
	offer, err := record.separateRepairOffer(revision)
	if err != nil {
		return unavailable, "", architectureRepairUnavailable()
	}
	if offer == architectureRepairNeedsFlow {
		return genhighbay.NewSeparateArchitectureRepairNeedsFinishedFlow(&genhighbay.ArchitectureRepairNeedsFinishedFlow{}), "", nil
	}
	target := revision.architectureReview.Target
	original, err := c.cards.originalBrief(record)
	if err != nil || original.Delivery == nil || original.Delivery.DesignTarget == nil {
		return unavailable, "", architectureRepairUnavailable()
	}
	if original.Delivery.Commit != target.Commit || !c.sameAdoptionTarget(target, *original.Delivery.DesignTarget) {
		return unavailable, "", architectureRepairCheckoutChanged()
	}
	if briefNeedsMigration(original) || original.Delivery.Migration != nil || original.Delivery.Planning {
		return unavailable, "", nil
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, branch, checkout, err := readDrawingReviewCheckout(work, target)
	if err != nil {
		otel.Handle(err)
		return genhighbay.NewSeparateArchitectureRepairBlocked(&genhighbay.DrawingReviewPrerequisiteBlocker{
			Reason: "prerequisites_unavailable",
		}), "", nil
	}
	if branch == "" || checkout.Commit != target.Commit {
		return genhighbay.NewSeparateArchitectureRepairStartingCheckoutChanged(&genhighbay.DrawingReviewStartingCommit{
			StartingCommit: target.Commit,
		}), "", nil
	}
	requirements, blocker, err := c.drawingReviewRequirements(work, repo, prefix, string(target.Commit), revision.architectureReview)
	if err != nil {
		otel.Handle(err)
		blocker = "prerequisites_unavailable"
	}
	if blocker != "" {
		return genhighbay.NewSeparateArchitectureRepairBlocked(&genhighbay.DrawingReviewPrerequisiteBlocker{Reason: blocker}), "", nil
	}
	return genhighbay.NewSeparateArchitectureRepairAvailable(&genhighbay.SeparateArchitectureRepairAvailable{
		RepairChangeID: record.nextArchitectureRepairID(revision.card.RequestRevision),
		Prerequisites:  requirements.additions(),
	}), branch, nil
}

// architectureRepairIn identifies a repair among the exact agreements.
func architectureRepairIn(agreements []buildAgreement, changeID string) bool {
	return slices.ContainsFunc(agreements, func(agreement buildAgreement) bool { return agreement.ChangeID == changeID })
}

// architectureRepairMergePending reports when the owner already approved
// Git integration for the repair and Highbay still has to settle it.
func architectureRepairMergePending(build *buildFile, changeID string) bool {
	if build == nil || build.MergeAttempt == nil {
		return false
	}
	return slices.ContainsFunc(build.Targets, func(target publishedBuildTarget) bool {
		return target.ID == build.MergeAttempt.TargetID && architectureRepairIn(target.Agreements, changeID)
	})
}

// separateArchitectureRepair returns only the action the owner can take from
// the current revision. It reads the same saved choice that controls Agreement.
// The caller holds the card lock.
func (c *ControlPlane) separateArchitectureRepair(
	ctx context.Context, record storedChangeCard, revision storedRevision, current bool,
) (genhighbay.SeparateArchitectureRepair, error) {
	if current {
		if repair := record.drawingReviewForProposal(); repair != nil {
			progress, err := c.drawingReviewStatus(ctx, record, *repair)
			if err != nil {
				otel.Handle(err)
				change := &genhighbay.ArchitectureRepairChange{ChangeID: repair.ChangeID}
				return genhighbay.NewSeparateArchitectureRepairLandingUnavailable(change), nil
			}
			if progress.choice.Kind() != "" {
				return progress.choice, nil
			}
		}
		offer, _, err := c.currentArchitectureRepairOffer(ctx, record, revision)
		if err != nil && !expectedRequestRefusal(err) {
			return genhighbay.SeparateArchitectureRepair{}, err
		}
		if err == nil {
			return offer, nil
		}
	}
	return genhighbay.NewSeparateArchitectureRepairUnavailable(&genhighbay.NoSeparateArchitectureRepair{}), nil
}

// authorizedArchitectureRepair reads the owner choice behind a repair brief.
// When a feature has moved on, the old repair remains visible in its history.
func (s *cardStore) authorizedArchitectureRepair(brief briefRecord) (bool, error) {
	if brief.ArchitectureRepairFor == "" {
		return true, nil
	}
	_, repair, err := s.openArchitectureRepairForBrief(brief)
	return repair != nil, err
}

// openArchitectureRepairForBrief finds the original proposal for the brief's
// owner and returns its repair if this brief names the current work.
func (s *cardStore) openArchitectureRepairForBrief(
	brief briefRecord,
) (storedChangeCard, *savedArchitectureRepair, error) {
	record, found, err := s.loadWorkflow(brief.ArchitectureRepairFor)
	if err != nil {
		return storedChangeCard{}, nil, err
	}
	if !found || record.owner != brief.Owner {
		return storedChangeCard{}, nil, errors.New("a drawing review has no original proposal for its owner")
	}
	repair := record.openArchitectureRepair()
	if repair == nil || repair.ChangeID != brief.ChangeID {
		return record, nil, nil
	}
	return record, repair, nil
}

// architectureRepairForBuild restricts a repair to a build for its own
// agreement on the exact starting branch and commit the owner approved.
func (s *cardStore) architectureRepairForBuild(target buildTarget) (*savedArchitectureRepair, error) {
	for _, agreement := range target.Agreements {
		brief, _, err := s.loadBrief(agreement.ChangeID)
		if err != nil {
			return nil, err
		}
		if brief.ArchitectureRepairFor == "" {
			continue
		}
		feature, repair, err := s.openArchitectureRepairForBrief(brief)
		if err != nil {
			return nil, err
		}
		if repair == nil {
			return nil, genhighbay.MakeConflict(errors.New("This separate drawing review is closed. Reopen its original feature."))
		}
		offer, err := feature.separateRepairOffer(feature.latest())
		if err != nil {
			return nil, err
		}
		if offer != architectureRepairAvailable {
			return nil, genhighbay.MakeUnprocessable(errors.New("The starting design no longer proves an eligible drawing review. Reopen the original proposal."))
		}
		if len(target.Agreements) != 1 {
			return nil, genhighbay.MakeUnprocessable(errors.New("Build the drawing review by itself, then continue the original feature."))
		}
		if target.ProjectCommit != string(repair.StartingCommit) || target.ProjectBranch != repair.Branch {
			return nil, drawingReviewBuildCheckoutChanged(repair)
		}
		return repair, nil
	}
	return nil, nil
}

// drawingReviewBuildCheckoutChanged names the approved checkout and directs
// the owner to the original proposal's actions for the current Build state.
func drawingReviewBuildCheckoutChanged(repair *savedArchitectureRepair) error {
	return genhighbay.MakeConflict(fmt.Errorf(
		"This drawing review uses the original branch %q at commit %s. If the branch is still at this commit, save your project edits before switching back. "+
			"If it has moved, keep your current checkout and open Architecture review on the original proposal.",
		repair.Branch, repair.StartingCommit,
	))
}

// checkArchitectureRepairMerge binds review and Merge admission to the
// starting tree. A later checkout cannot expand the repair's reviewed scope.
func (s *cardStore) checkArchitectureRepairMerge(target buildTarget, branch, commit string) error {
	repair, err := s.architectureRepairForBuild(target)
	if err != nil || repair == nil {
		return err
	}
	if branch != repair.Branch || commit != string(repair.StartingCommit) {
		return genhighbay.MakeUnprocessable(errors.New(
			"Highbay can merge this drawing review only from its starting branch and commit. " +
				"If you merge outside Highbay, include both the checked drawings and tests. " +
				"To abandon the review, use Set aside in Build, then Abandon drawing review on the original proposal.",
		))
	}
	return nil
}

// requireArchitectureRepairAuthority admits work only while the separately
// requested repair is open. It leaves ordinary requests to their own gates.
func (s *cardStore) requireArchitectureRepairAuthority(brief briefRecord) error {
	authorized, err := s.authorizedArchitectureRepair(brief)
	if err != nil {
		return err
	}
	if !authorized {
		return genhighbay.MakeConflict(errors.New("This separate drawing review is closed. Reopen the original feature to see its current step."))
	}
	return nil
}

// architectureAgreementBlocker applies the same repair decisions to Studio,
// Workspace, and the operation that records Agreement.
func (c *ControlPlane) architectureAgreementBlocker(ctx context.Context, record storedChangeCard) (*genhighbay.StudioAgreementBlocker, error) {
	if blocker := record.architectureRepairBlocker(); blocker != nil {
		return blocker, nil
	}
	if repair := record.drawingReviewForProposal(); repair != nil && repair.Abandoned {
		target := record.latest().architectureReview.Target
		root, err := openSavedAdoptionRoot(target)
		var head string
		if err == nil {
			_, _, head, err = currentProjectCommit(ctx, target.Directory)
			err = errors.Join(err, root.Close())
		}
		if err != nil || head != string(repair.StartingCommit) {
			return &genhighbay.StudioAgreementBlocker{
				Kind:    "architecture_repair",
				Message: "The checkout changed after this proposal. Open the feature to allow a fresh proposal on the current commit.",
			}, nil
		}
	}
	brief, _, err := c.cards.loadBrief(record.card.ChangeID)
	if err != nil {
		return nil, err
	}
	open, err := c.cards.authorizedArchitectureRepair(brief)
	if err != nil || open {
		return nil, err
	}
	return &genhighbay.StudioAgreementBlocker{
		Kind: "architecture_repair", TargetKey: &brief.ArchitectureRepairFor,
		Message: "This separate drawing review is closed. Reopen the original feature to see its current step.",
	}, nil
}

// deliverArchitectureBrief uses the same durable once-only notice as other
// accepted requests. There is no feature notice before explicit Continue.
func (c *ControlPlane) deliverArchitectureBrief(brief briefRecord) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return
	}
	c.work.start(checkWork, func() {
		if err := c.deliverRepositoryBrief(c.serverCtx, brief.ChangeID, brief.Delivery.Commit, false); err != nil &&
			!expectedRequestRefusal(err) {
			otel.Handle(err)
		}
	})
}

// architectureRepairUnavailable names a failure for which the owner can
// reopen the same proposal without losing the original request.
func architectureRepairUnavailable() error {
	return genhighbay.MakeUnavailable(errors.New("Highbay could not check or save the drawing review. Reopen the proposal and try again."))
}

// architectureRepairCheckoutChanged prompts the current owner to return to
// the exact branch and commit behind the selected choice.
func architectureRepairCheckoutChanged() error {
	return genhighbay.MakeConflict(errors.New("Check out the drawing review's original project folder and the commit shown for this step."))
}

// offersSeparateRepair requires a proven original drawing gap, rather than
// unknown evidence, a missing service binding, or a feature-only change.
func (review *proposalArchitectureReview) offersSeparateRepair() bool {
	return review.offersKeep() && len(review.Original.Systems) != 0 &&
		len(review.Original.UnboundServices) == 0 && !hasAuthoredCoverage(review.Original)
}

// separateRepairOffer uses the exact starting evaluation saved with the
// feature. A separate Build reuses a finished Flow to check its drawings.
func (record storedChangeCard) separateRepairOffer(revision storedRevision) (architectureRepairOffer, error) {
	if !revision.architectureReview.offersSeparateRepair() {
		return architectureRepairUnavailableOffer, nil
	}
	workflow, err := record.store.agreementWorkflow(revision.baselineEval, revision.baselineEvaluation)
	if err != nil {
		return architectureRepairUnavailableOffer, err
	}
	if !workflowHasCompleteFlow(workflow) {
		return architectureRepairNeedsFlow, nil
	}
	return architectureRepairAvailable, nil
}

// nextArchitectureRepairID names the available repair from the owner, exact
// proposal and saved repair history. An interrupted brief save keeps the ID
// until the feature records its repair, even if the owner reloads or restarts.
func (record storedChangeCard) nextArchitectureRepairID(revision string) string {
	return briefIdentity(record.owner, "architecture-repair:"+record.card.ChangeID, revision, len(record.architectureRepairs))
}

// architectureRepair reads an accepted repair by its own identity.
func (record storedChangeCard) architectureRepair(id string) *savedArchitectureRepair {
	index := slices.IndexFunc(record.architectureRepairs, func(repair savedArchitectureRepair) bool {
		return repair.ChangeID == id
	})
	if index < 0 {
		return nil
	}
	return &record.architectureRepairs[index]
}

// holdsFeatureFor reports whether the owner's original proposal still waits
// for this exact repair or for a refreshed proposal on its landing.
func (record storedChangeCard) holdsFeatureFor(repair *savedArchitectureRepair) bool {
	latest := record.latest().card
	return (!repair.Abandoned || repair.Refresh != nil) && latest.Status == StatusNeedsConfirmation &&
		latest.RequestRevision == repair.ProposalRevision
}

// activeArchitectureRepair finds the owner's separate work for this proposal.
func (record storedChangeCard) activeArchitectureRepair() *savedArchitectureRepair {
	if repair := record.drawingReviewForProposal(); repair != nil && record.holdsFeatureFor(repair) {
		return repair
	}
	return nil
}

// drawingReviewForProposal selects the most recent choice for the current
// pending proposal. An abandoned review can still need a fresh feature scope.
func (record storedChangeCard) drawingReviewForProposal() *savedArchitectureRepair {
	if len(record.architectureRepairs) == 0 {
		return nil
	}
	latest := record.latest().card
	if latest.Status != StatusNeedsConfirmation || record.agreedRevision() != "" {
		return nil
	}
	for i := len(record.architectureRepairs) - 1; i >= 0; i-- {
		repair := &record.architectureRepairs[i]
		if repair.ProposalRevision == latest.RequestRevision {
			return repair
		}
	}
	return nil
}

// openArchitectureRepair names the choice while it can still accept drawing
// work. An authorized refresh uses the original feature's draft instead.
func (record storedChangeCard) openArchitectureRepair() *savedArchitectureRepair {
	if repair := record.activeArchitectureRepair(); repair != nil && repair.Refresh == nil {
		return repair
	}
	return nil
}

// checkArchitectureRepairRevision stops the original draft from overwriting
// the same proposal until the owner continues it and requests a new evaluation.
func (record storedChangeCard) checkArchitectureRepairRevision(refreshOpID *string) error {
	repair := record.activeArchitectureRepair()
	if repair == nil {
		return nil
	}
	if repair.Refresh == nil {
		return genhighbay.MakeConflict(errors.New("Wait for the owner to continue this feature after its drawing review."))
	}
	if refreshOpID == nil {
		return genhighbay.MakeConflict(errors.New("Refresh the feature's design on the authorized commit before revising this proposal."))
	}
	return nil
}

// architectureRepairBlocker is the one reason Agreement waits in both reads
// and the write until a fresh feature proposal replaces the old one.
func (record storedChangeCard) architectureRepairBlocker() *genhighbay.StudioAgreementBlocker {
	repair := record.activeArchitectureRepair()
	if repair == nil {
		return nil
	}
	message := "This proposal is on hold. Check Architecture review for the next step."
	if repair.Refresh != nil {
		message = "The Architect needs to refresh this proposal on the authorized commit before Agreement."
	}
	return &genhighbay.StudioAgreementBlocker{Kind: "architecture_repair", TargetKey: &repair.ChangeID, Message: message}
}
