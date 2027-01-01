// This file queues an owner's request to update a proposal on committed project source.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	goa "goa.design/goa/v3/pkg"
)

// proposalRefreshPermission carries the saved Start and program choices that
// must still hold when the owner queues a refresh on a different commit.
type proposalRefreshPermission struct {
	brief        briefRecord
	work         architectureBriefWork
	programs     agreementPrograms
	predecessors proposalPredecessors
	// buildCommit is the pinned project commit of an open Build.
	buildCommit string
	// startCommit is the only source allowed before the project finishes setup.
	startCommit string
}

// RequestProposalRefresh returns the saved update for the exact proposal and
// project commit the owner selected. Asking again on a second tab uses the same
// unfinished update. Only the Architect can publish a new proposal from it.
func (c *ControlPlane) RequestProposalRefresh(
	ctx context.Context, p *genhighbay.RequestProposalRefreshPayload,
) (*genhighbay.DesignUpdate, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner can request a proposal refresh"))
	}
	if !cardFileDigestPattern.MatchString(p.RequestRevision) {
		return nil, genhighbay.MakeUnprocessable(errors.New("provide the proposal revision"))
	}
	if err := validateProposalSource(p.ChangeID, p.Source); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if len(p.IdempotencyKey) == 0 || len(p.IdempotencyKey) > 128 {
		return nil, genhighbay.MakeUnprocessable(errors.New("idempotency_key must be 1 to 128 bytes"))
	}
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	item := genhighbay.DesignUpdate{
		Source: "request",
		Base:   designRevisionBase(p.RequestRevision),
		Input: genhighbay.NewDesignUpdateEditProjectRefresh(&genhighbay.DesignUpdateEditBranchProjectRefresh{
			Source: p.Source, Instructions: p.Instructions,
		}),
	}
	c.mu.RLock()
	observed, err := c.ownedCard(principal, p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if saved, err := observed.replayDesignUpdate(p.IdempotencyKey, item); saved != nil || err != nil {
		return saved, err
	}
	wsDir, commit := c.activeWorkspaceDir, string(p.Source.ProjectCommit)
	permission, comparisonMissing, readErr := c.checkProposalRefreshSource(ctx, observed, wsDir, p.RequestRevision, p.Source)

	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return nil, err
	}
	if saved, err := current.replayDesignUpdate(p.IdempotencyKey, item); saved != nil || err != nil {
		return saved, err
	}
	if current.latest().card.RequestRevision != p.RequestRevision {
		return nil, genhighbay.MakeConflict(errors.New("the proposal changed; reopen it before asking for a refresh"))
	}
	if update := current.unfinishedProposalRefresh(p.RequestRevision, item.Input); update != nil {
		update.RetryAliases = append(update.RetryAliases, p.IdempotencyKey)
		if err := c.cards.save(current); err != nil {
			return nil, err
		}
		return &update.Item, nil
	}
	if readErr != nil {
		return nil, readErr
	}
	revision, checked := current.latest(), observed.latest()
	if !sameProposalDependencySource(checked, revision) {
		return nil, genhighbay.MakeConflict(errors.New("the proposal’s dependency comparison changed; reopen the proposal before asking for a refresh"))
	}
	latestPermission, allowed, err := c.proposalRefreshAllowed(ctx, current, wsDir, comparisonMissing)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	if !allowed || latestPermission.brief.ScopeRevision != permission.brief.ScopeRevision ||
		latestPermission.work != permission.work || latestPermission.buildCommit != permission.buildCommit ||
		!latestPermission.allowsCommit(commit) {
		return nil, genhighbay.MakeConflict(errors.New("open the current request in Work to see its next step"))
	}
	if err := latestPermission.predecessors.require(p.Source); err != nil {
		return nil, err
	}
	programs, err := c.proposalRefreshPrograms(current, latestPermission.predecessors)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	if err := permission.programs.admit(programs); err != nil {
		return nil, genhighbay.MakeConflict(err)
	}
	if permission.buildCommit == "" {
		_, _, head, err := currentProjectCommit(ctx, wsDir)
		if err != nil {
			return nil, genhighbay.MakeUnavailable(err)
		}
		if head != commit {
			return nil, genhighbay.MakeConflict(errors.New("the project commit changed; reopen the proposal before asking for a refresh"))
		}
	}
	_, device, inode, _, err := openWorkspaceRootAndStat(wsDir)
	if err != nil || device != c.boundWorkspaceDev || inode != c.boundWorkspaceIno {
		return nil, genhighbay.MakeConflict(errors.New("the project folder changed; reopen the proposal before asking for a refresh"))
	}
	saved := current.queueDesignUpdate(p.IdempotencyKey, item)
	if err := c.cards.save(current); err != nil {
		return nil, err
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	return saved, nil
}

// validateProposalSource checks the project commit and distinct earlier
// revisions at the request and saved record boundaries.
func validateProposalSource(changeID string, source *genhighbay.ProposalSource) error {
	if source == nil || !commitIDPattern.MatchString(string(source.ProjectCommit)) {
		return errors.New("provide the selected project commit")
	}
	for _, revision := range source.EarlierRevisions {
		if revision == nil {
			return errors.New("provide an exact revision for each selected earlier request")
		}
	}
	return validateDesignPredecessors(changeID, changeRevisions(source.EarlierRevisions))
}

// studioProposalDependencies shows the exact comparison the owner can agree
// to. Any recovery for a new proposal is evaluated as a separate action.
func (c *ControlPlane) studioProposalDependencies(
	ctx context.Context, snapshot *genhighbay.StudioSnapshot, record storedChangeCard, revision storedRevision,
	workspace string, ownerView bool,
) *genhighbay.StudioAgreementBlocker {
	review, err := c.readProposalDependencyChanges(ctx, workspace, revision)
	var blocker *genhighbay.StudioAgreementBlocker
	var failure *genhighbay.UnavailableDependencyComparison
	if err != nil {
		recordProposalComparisonError(ctx, err, "read proposal dependency comparison")
		failure = dependencyComparisonFailure(revision, err).current
		blocker = dependencyComparisonBlocker(failure)
	}
	if !ownerView {
		return blocker
	}
	if blocker == nil {
		files := make([]genhighbay.DependencyFile, 0, len(review.Files))
		for _, file := range review.Files {
			files = append(files, file.Name)
		}
		snapshot.DependencyChanges = genhighbay.NewDependencyChangesCompared(
			&genhighbay.ComparedDependencies{Files: files},
		)
	} else {
		snapshot.DependencyChanges = genhighbay.NewDependencyChangesUnavailable(failure)
		if !missingProposalComparison(err) || errors.Is(err, errProposalSavedSource) {
			return blocker
		}
	}
	snapshot.ProposalRecovery = c.studioProposalRecovery(
		ctx, record, revision, workspace, blocker, snapshot.SubjectKind == "confirmed",
	)
	return blocker
}

// studioProposalRecovery explains a blocked start or offers an authorized
// refresh. An open Build uses its pinned source and does not need this checkout.
func (c *ControlPlane) studioProposalRecovery(
	ctx context.Context, record storedChangeCard, revision storedRevision, workspace string,
	blocker *genhighbay.StudioAgreementBlocker, confirmed bool,
) genhighbay.ProposalRecovery {
	c.mu.RLock()
	permission, allowed, err := c.proposalRefreshAllowed(ctx, record, workspace, blocker != nil)
	c.mu.RUnlock()
	if err != nil {
		recordProposalComparisonError(ctx, err, "read proposal refresh permission")
	}
	if err != nil || !allowed {
		return genhighbay.ProposalRecovery{}
	}
	if permission.predecessors.blocked != "" {
		return genhighbay.NewProposalRecoveryRestoreProposalSource(
			&genhighbay.ProposalRecoveryBranchRestoreProposalSource{
				Reason: permission.predecessors.blocked, RelatedRevision: permission.predecessors.blockRelated,
			},
		)
	}
	target, reason, err := c.proposalRefreshCheckout(ctx, workspace, revision, blocker, permission, confirmed)
	if err != nil {
		recordProposalComparisonError(ctx, err, "check the project commit for a proposal refresh")
	}
	if err != nil || target.commit == "" || !permission.allowsCommit(target.commit) {
		return genhighbay.ProposalRecovery{}
	}
	c.mu.RLock()
	permission.programs, err = c.proposalRefreshPrograms(record, permission.predecessors)
	c.mu.RUnlock()
	if err != nil {
		recordProposalComparisonError(ctx, err, "read program choices for a proposal refresh")
		return genhighbay.ProposalRecovery{}
	}
	if permission.programs.refusal != "" && len(permission.predecessors.selected) == 0 &&
		(record.proposed != nil || record.agreedRevision() == "") {
		// Agree already shows the reason a waiting proposal lost its program.
		return genhighbay.ProposalRecovery{}
	}
	if err := c.checkProposalRefreshPermission(ctx, permission, target); err != nil {
		var refusal *goa.ServiceError
		message := "Highbay couldn’t check whether this checkout can supply an updated proposal. Reopen the proposal to try again."
		if errors.As(err, &refusal) && refusal.Name == "unprocessable" {
			message = refusal.Message
		} else {
			recordProposalComparisonError(ctx, err, "check proposal refresh permission")
		}
		var related *genhighbay.ChangeRevision
		for _, ref := range permission.predecessors.selected {
			if ref.ChangeID == permission.programs.request {
				related = &genhighbay.ChangeRevision{ChangeID: ref.ChangeID, RequestRevision: ref.RequestRevision}
				break
			}
		}
		return genhighbay.NewProposalRecoveryRestoreProposalSource(
			&genhighbay.ProposalRecoveryBranchRestoreProposalSource{Reason: message, RelatedRevision: related},
		)
	}
	return genhighbay.NewProposalRecoveryRequestUpdatedProposal(
		&genhighbay.ProposalRecoveryBranchRequestUpdatedProposal{
			Reason: reason, Source: &genhighbay.ProposalSource{
				ProjectCommit: genhighbay.RepositoryCommit(target.commit), EarlierRevisions: revisionReferences(permission.predecessors.selected),
			},
		},
	)
}

// proposalRefreshBuildState distinguishes a pinned Build from the next Start
// and reads a landing Git has already observed from the caller's saved Build
// record. The caller holds the card lock.
func (c *ControlPlane) proposalRefreshBuildState(
	ctx context.Context, record storedChangeCard, builds projectBuilds,
) (commit string, landed bool, err error) {
	merge, err := c.observedHeldMerge(ctx, builds)
	if err != nil && !errors.Is(err, errBuildRunsUnreadable) {
		return "", false, err
	}
	builds = builds.withObservedMerge(merge)
	provenance, _, err := c.cards.loadMadeFrom()
	if err != nil {
		return "", false, err
	}
	selected := projectStatusSelection{record: record, builds: builds}
	if build := builds.savedOpenBuild(provenance); build != nil {
		if target := build.newestAcceptedTarget(); target != nil {
			commit = target.ProjectCommit
		} else {
			return "", false, errors.New("the open Build does not have a committed project source for a proposal refresh")
		}
	}
	return commit, selected.agreedRevisionLanded(), nil
}

// proposalRefreshAllowed protects drawing reviews, pinned Builds and landed
// agreements. It names the only allowed commit during first use. The caller
// holds the card lock.
func (c *ControlPlane) proposalRefreshAllowed(
	ctx context.Context, record storedChangeCard, workspace string, comparisonMissing bool,
) (proposalRefreshPermission, bool, error) {
	var permission proposalRefreshPermission
	if record.drawingReviewForProposal() != nil || record.firstUnfinishedDesignUpdate() != nil {
		return permission, false, nil
	}
	brief, _, err := c.cards.loadBrief(record.card.ChangeID)
	if err != nil || brief.ArchitectureRepairFor != "" {
		return permission, false, err
	}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return permission, false, err
	}
	open, landed, err := c.proposalRefreshBuildState(ctx, record, builds)
	if err != nil || landed || open != "" && record.proposed == nil && record.agreedRevision() != "" {
		return permission, false, err
	}
	predecessors, err := c.selectProposalRefreshPredecessors(record, builds)
	if err != nil {
		return permission, false, err
	}
	if open != "" && !comparisonMissing && len(predecessors.selected) == 0 && predecessors.blocked == "" {
		return permission, false, nil
	}
	permission.buildCommit = open
	permission.predecessors = predecessors
	established, err := c.firstUseEnded(ctx)
	if err != nil {
		return permission, false, err
	}
	if !established {
		target := brief.authorizedTarget(migrationAuthorization{})
		if target == nil || target.Directory != workspace {
			return permission, false, nil
		}
		permission.startCommit = string(target.Commit)
	}
	work, err := c.cards.classifyArchitectureBrief(brief, record)
	if err != nil || work.state != architectureBriefOrdinary {
		return permission, false, err
	}
	permission.brief, permission.work = brief, work
	return permission, true, nil
}

// proposalRefreshPrograms binds the latest revision's program choices only
// when there is a candidate new source. The caller holds the card lock.
func (c *ControlPlane) proposalRefreshPrograms(
	record storedChangeCard, predecessors proposalPredecessors,
) (agreementPrograms, error) {
	revision := record.latest()
	workflow, err := record.revisionWorkflow(revision)
	if err != nil {
		return agreementPrograms{}, err
	}
	card := *revision.card
	card.BasedOn = revisionReferences(predecessors.basis)
	revision.card = &card
	if len(predecessors.selected) == 0 {
		return c.bindAgreementPrograms(record.owner, revision, workflow)
	}
	if refusal, err := c.checkSelectedEarlierPrograms(record.owner, predecessors.selected); err != nil || refusal.refusal != "" {
		return refusal, err
	}
	brief, _, err := c.cards.loadBrief(record.card.ChangeID)
	if err != nil {
		return agreementPrograms{}, err
	}
	earlier, err := c.earlierProposalPrograms(record.owner, card.BasedOn)
	if err != nil {
		if expectedRequestRefusal(err) {
			return agreementPrograms{refusal: err.Error()}, nil
		}
		return agreementPrograms{}, err
	}
	plan := proposalProgramLayout{commit: revision.madeFrom.projectCommit()}
	if workflow != nil && workflow.Services != nil {
		plan.locations, plan.newCode, plan.programs = workflow.Services.Locations, workflow.Services.NewServiceCode, workflow.Services.AdoptedPrograms
	}
	// A new prerequisite's program is absent from the old proposal. Use the
	// checked grant from the prerequisite itself. Retained services must still
	// match the reviewed locations in the old proposal.
	var target adoptionTarget
	if brief.Delivery != nil && brief.Delivery.DesignTarget != nil {
		target = *brief.Delivery.DesignTarget
	}
	added := make(map[string]proposalProgramGrant)
	for _, service := range slices.Sorted(maps.Keys(earlier.pending)) {
		grant := earlier.pending[service]
		if _, alreadyAdopted := plan.programs[service]; alreadyAdopted {
			continue
		}
		if !c.sameProposalProgramModule(grant.target, target) {
			return agreementPrograms{request: grant.request.ChangeID,
				refusal: "An earlier request selected its program in a different repository module. Review that request before updating this proposal."}, nil
		}
		added[service] = grant
		if _, retained := plan.locations[service]; !retained {
			delete(earlier.pending, service)
		}
	}
	grants, err := c.bindProgramsInRevision(brief, plan, earlier)
	if err != nil {
		if expectedRequestRefusal(err) {
			return agreementPrograms{refusal: err.Error()}, nil
		}
		return agreementPrograms{}, err
	}
	maps.Copy(grants, added)
	return agreementPrograms{grants: grants}, nil
}

// checkSelectedEarlierPrograms requires each chosen, unmerged earlier design
// to still have its own program permission. The later request cannot supply it.
// The caller holds the card lock. The refresh checks the granted histories
// against the chosen project commit after releasing it.
func (c *ControlPlane) checkSelectedEarlierPrograms(
	owner string, selected []changeRevision,
) (agreementPrograms, error) {
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return agreementPrograms{}, err
	}
	for _, ref := range selected {
		record, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return agreementPrograms{}, err
		}
		if !found || record.owner != owner {
			return agreementPrograms{request: ref.ChangeID, refusal: "The selected earlier design is unavailable. Reopen this proposal."}, nil
		}
		state, err := record.earlierRequestState(ref, StatusNeedsConfirmation)
		if err != nil {
			return agreementPrograms{}, err
		}
		if programPredecessorStanding(builds, ref, state) == programMerged {
			continue
		}
		revision, found, err := record.revisionMetadataAt(ref.RequestRevision)
		if err != nil {
			return agreementPrograms{}, err
		}
		if !found {
			return agreementPrograms{request: ref.ChangeID, refusal: "The selected earlier revision is unavailable. Reopen this proposal."}, nil
		}
		workflow, err := record.revisionWorkflow(revision)
		if err != nil {
			return agreementPrograms{}, err
		}
		programs, err := c.bindAgreementPrograms(owner, revision, workflow)
		if err != nil {
			return agreementPrograms{}, err
		}
		if programs.refusal != "" {
			return agreementPrograms{request: ref.ChangeID, refusal: fmt.Sprintf("Open “%s” and review its existing program before updating this proposal. %s", revision.card.Summary, programs.refusal)}, nil
		}
	}
	return agreementPrograms{}, nil
}

// allowsCommit keeps first-use refreshes on the request's saved Start commit.
func (permission proposalRefreshPermission) allowsCommit(commit string) bool {
	return (permission.startCommit == "" || permission.startCommit == commit) &&
		(permission.buildCommit == "" || permission.buildCommit == commit)
}

// checkProposalRefreshPermission uses the same Start and Git history rules as
// publishing an evaluated revision. The caller does not hold the card lock.
func (c *ControlPlane) checkProposalRefreshPermission(
	ctx context.Context, permission proposalRefreshPermission, target draftProjectRevision,
) error {
	const checkoutRecovery = "Return to a project checkout that contains the commit where the existing program was selected and restores its Go module, then reopen this proposal."
	if permission.programs.refusal != "" {
		return genhighbay.MakeUnprocessable(errors.New(permission.programs.refusal))
	}
	mod, err := readCommittedGoMod(ctx, target.repo, target.prefix, target.commit)
	if err != nil {
		return err
	}
	if !mod.present {
		return genhighbay.MakeUnprocessable(errors.New("The current checkout has no committed go.mod. Restore the reviewed project checkout, then reopen this proposal."))
	}
	for _, grant := range permission.programs.grants {
		if grant.modulePrefix != target.prefix {
			return genhighbay.MakeUnprocessable(errors.New("The selected project commit belongs to a different module from a reviewed program. Restore the reviewed project module and reopen this proposal."))
		}
	}
	brief := permission.brief
	if selectedProposalProgram(brief) != "" && target.commit != string(brief.Delivery.Commit) {
		if err := c.checkLaterProposalCommit(ctx, *brief.Delivery, permission.work, target.commit); err != nil {
			var refusal *goa.ServiceError
			if errors.As(err, &refusal) && refusal.Name == "unprocessable" {
				return genhighbay.MakeUnprocessable(errors.New(checkoutRecovery))
			}
			return err
		}
	}
	if err := c.checkProgramHistories(ctx, permission.programs.grants, target.commit); err != nil {
		var refusal *goa.ServiceError
		if errors.As(err, &refusal) && refusal.Name == "unprocessable" {
			return genhighbay.MakeUnprocessable(errors.New(checkoutRecovery))
		}
		return err
	}
	return nil
}

// proposalRefreshCheckout selects the current commit only when the exact
// comparison is missing or a new Build could not use its manifest or program.
func (c *ControlPlane) proposalRefreshCheckout(
	ctx context.Context, workspace string, revision storedRevision, blocker *genhighbay.StudioAgreementBlocker,
	permission proposalRefreshPermission, confirmed bool,
) (draftProjectRevision, string, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, commit, err := currentProjectCommit(ctx, workspace)
	if err != nil || commit == "" {
		return draftProjectRevision{}, "", err
	}
	target := draftProjectRevision{repo: repo, prefix: prefix, commit: commit}
	if permission.buildCommit != "" {
		target.commit = permission.buildCommit
	}
	if permission.predecessors.added {
		return target, "A revised earlier request now needs an additional design. Review the new prerequisite and the revised designs in order.", nil
	}
	if len(permission.predecessors.selected) != 0 {
		return target, "Review the earlier requests this proposal will use.", nil
	}
	if blocker != nil {
		return target, "Highbay couldn’t verify the original dependency comparison. Request an updated proposal to review dependencies on this commit.", nil
	}
	var refusal *goa.ServiceError
	if err := checkBuildProgramHistory(ctx, repo, revision, commit, ""); err != nil {
		if !errors.As(err, &refusal) || refusal.Name != "conflict" {
			return draftProjectRevision{}, "", err
		}
		return target, "A new Build from the current checkout cannot use the version of the existing program reviewed here. Request an updated proposal for this checkout.", nil
	}
	err = c.cards.checkAgreedBuildGoMod(ctx, repo, prefix, commit, revision.designCommit, revision.madeFrom, revision.dependencyReview)
	if err == nil {
		return draftProjectRevision{}, "", nil
	}
	if !errors.As(err, &refusal) || refusal.Name != "design_changed_outside" {
		return draftProjectRevision{}, "", err
	}
	if confirmed {
		return target, "The current checkout has an unreviewed go.mod. To build on this checkout, request an updated proposal.", nil
	}
	return target, "The current checkout has an unreviewed go.mod. You can save the reviewed design. To build on this checkout, request an updated proposal.", nil
}

// proposalRefreshPublishError gives the owner a way to recover an assignment
// served from a committed checkout that can no longer supply the chosen program.
func (c *ControlPlane) proposalRefreshPublishError(
	ctx context.Context, selected genhighbay.RepositoryCommit, permissionErr error,
) error {
	var refusal *goa.ServiceError
	if !errors.As(permissionErr, &refusal) || refusal.Name != "unprocessable" {
		return permissionErr
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	_, _, head, err := currentProjectCommit(ctx, c.currentWorkspaceDir())
	if err != nil || head == string(selected) {
		return permissionErr
	}
	return genhighbay.MakeConflict(errors.New("The project checkout moved after this Design update was requested. Ask the project owner to open Design updates, choose Withdraw request, and reopen the proposal for the current commit."))
}

// checkProposalRefreshSource reads the selected commit and authorized program
// history outside the card lock. The queue write rechecks the saved inputs.
func (c *ControlPlane) checkProposalRefreshSource(
	ctx context.Context, record storedChangeCard, workspace, revision string, source *genhighbay.ProposalSource,
) (proposalRefreshPermission, bool, error) {
	var permission proposalRefreshPermission
	commit := string(source.ProjectCommit)
	current := record.latest()
	if current.card.RequestRevision != revision || !current.reviewsDependencies() {
		return permission, false, genhighbay.MakeConflict(errors.New("the proposal changed; reopen it before asking for a refresh"))
	}
	_, err := c.readProposalDependencyChanges(ctx, workspace, current)
	if errors.Is(err, errProposalSavedSource) {
		return permission, false, genhighbay.MakeUnprocessable(errors.New(dependencyComparisonNeedsRefresh))
	}
	missing := missingProposalComparison(err)
	var blocker *genhighbay.StudioAgreementBlocker
	if err != nil && !missing {
		return permission, false, genhighbay.MakeUnavailable(errors.New(dependencyComparisonFailure(current, err).current.Reason))
	}
	if missing {
		blocker = dependencyComparisonBlocker(dependencyComparisonFailure(current, err).current)
	}
	c.mu.RLock()
	permission, allowed, err := c.proposalRefreshAllowed(ctx, record, workspace, missing)
	if err == nil && allowed && permission.allowsCommit(commit) {
		permission.programs, err = c.proposalRefreshPrograms(record, permission.predecessors)
	}
	c.mu.RUnlock()
	if err != nil {
		return permission, missing, genhighbay.MakeUnavailable(err)
	}
	if !allowed || !permission.allowsCommit(commit) {
		return permission, missing, genhighbay.MakeConflict(errors.New("open the current request in Work to see its next step"))
	}
	if err := permission.predecessors.require(source); err != nil {
		return permission, missing, err
	}
	target, _, err := c.proposalRefreshCheckout(ctx, workspace, current, blocker, permission, false)
	if err != nil {
		return permission, missing, genhighbay.MakeUnavailable(err)
	}
	if target.commit != commit {
		return permission, missing, genhighbay.MakeConflict(errors.New("the proposal or project commit changed; reopen the proposal before asking for a refresh"))
	}
	if err := c.checkProposalRefreshPermission(ctx, permission, target); err != nil {
		var refusal *goa.ServiceError
		if errors.As(err, &refusal) && refusal.Name == "unprocessable" {
			return permission, missing, genhighbay.MakeConflict(err)
		}
		return permission, missing, genhighbay.MakeUnavailable(err)
	}
	prior, _, err := c.cards.readAuthoredDesignInputs(ctx, current.designCommit)
	if errors.Is(err, gitread.ErrMissingObject) {
		return permission, missing, genhighbay.MakeUnprocessable(errors.New(dependencyComparisonNeedsRefresh))
	}
	if err != nil {
		return permission, missing, genhighbay.MakeUnavailable(err)
	}
	if permission.buildCommit == "" {
		return permission, missing, checkProposalRefreshFiles(ctx, workspace, target, current, prior)
	}
	return permission, missing, nil
}

// unfinishedProposalRefresh finds the one queued job for this proposal and
// exact accepted input so simultaneous browser tabs can share its outcome.
func (record *storedChangeCard) unfinishedProposalRefresh(
	revision string, input genhighbay.DesignUpdateEdit,
) *savedDesignUpdate {
	for i := range record.designUpdates {
		update := &record.designUpdates[i]
		base, isRevision := update.Item.Base.From.AsRevision()
		if !isRevision || base.RequestRevision != revision || !sameDesignUpdateSubmission(input, update.Item.Input) {
			continue
		}
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
			return update
		}
	}
	return nil
}

// checkProposalRefreshFiles checks exactly the project's manifests, authored
// design files and embedded inputs the Architect's new proposal will consume.
func checkProposalRefreshFiles(
	ctx context.Context, workspace string, target draftProjectRevision,
	current storedRevision, prior map[string]string,
) error {
	files, entry, err := committedDesignAt(ctx, workspace, target.repo, target.prefix, target.commit)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	project := gitread.NewModuleSource(ctx, target.repo, target.prefix, target.commit)
	assets, err := embeddedDesignHashes(ctx, files, project, entry)
	if err = errors.Join(err, project.Close()); err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	names := append(designPaths(nil, files, prior), "go.mod", "go.sum")
	for name := range assets {
		names = append(names, name)
	}
	if current.madeFrom != nil {
		for name := range current.madeFrom.Embedded {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	args := []string{"status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--"}
	for _, name := range slices.Compact(names) {
		args = append(args, path.Join(target.prefix, name))
	}
	status, err := runGitRead(ctx, target.repo, args...)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	if changed, _, _ := strings.Cut(string(status), "\x00"); changed != "" {
		if len(changed) < 4 || changed[2] != ' ' {
			return genhighbay.MakeUnavailable(errors.New("Git did not identify the changed project file"))
		}
		return genhighbay.MakeConflict(fmt.Errorf(
			"commit the project changes to %q, then reopen the proposal and ask for a refresh", strings.TrimPrefix(changed[3:], target.prefix),
		))
	}
	return nil
}
