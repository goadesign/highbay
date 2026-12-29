// This file binds a proposed service's existing command to the request that selected it.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// programStanding is what became of the earlier request that chose a program.
type programStanding int

const (
	// programWithdrawn means the request was set aside or revised, so it gives no permission.
	programWithdrawn programStanding = iota
	// programPending means the request still waits for Agreement or its build.
	programPending
	// programMerged means the program's change is already part of the project.
	programMerged
)

// proposalProgramLayout is the committed service layout a proposal evaluates.
type proposalProgramLayout struct {
	commit    string
	locations map[string]importguard.ServiceLocation
	newCode   []string
	programs  map[string]designeval.AdoptedProgram
}

// proposalProgramGrant ties a service's command to a saved request's choice.
// An earlier grant names the exact revision that carried the choice. The
// proposal presenting the command owns the commit used to review its files.
type proposalProgramGrant struct {
	request changeRevision
	// start is the commit where the owner last started the request that chose the program.
	start string
	// proposed is the project commit of an earlier request's proposal. It is
	// empty when the current request chose the program.
	proposed     string
	location     importguard.ServiceLocation
	modulePrefix string
	target       adoptionTarget
}

// earlierPrograms separates the programs a proposal's earlier requests chose
// by whether their changes still wait. A merged program is part of the
// project, so it needs no permission from the proposals that followed it.
type earlierPrograms struct {
	pending, merged map[string]proposalProgramGrant
}

// agreementPrograms says which existing programs a waiting proposal may
// change. The proposal page, the workspace list and Agree all use it, so the
// owner can never agree to a program the page does not show.
type agreementPrograms struct {
	grants map[string]proposalProgramGrant
	// refusal tells the owner why Agree is unavailable, or is empty.
	refusal string
	// pageRefusal replaces refusal on the proposal page when that page already
	// shows the request or commits that refusal names.
	pageRefusal string
	// request is the change whose request chose the program that refusal
	// describes. It is empty when Highbay cannot name one.
	request string
	// ownerActs reports that the owner can now take the step refusal gives, so
	// the proposal belongs in Needs you.
	ownerActs bool
}

// proposalPermission is what the project's Git history allowed one proposal to
// use. The caller reads it before taking the card lock, so other requests
// never wait for Git. Publication then confirms that the saved request and its
// programs are the ones this check read.
type proposalPermission struct {
	// laterCommit is the accepted draft commit when it is not the Start commit.
	laterCommit string
	// programs are the existing programs whose commits share one history with the draft.
	programs map[string]proposalProgramGrant
}

// readProposalPermission checks the draft's commit and its existing programs
// against Git. commitFollowsStart says the draft must use the Start commit or
// one that follows it. The caller must not hold the card lock.
func (c *ControlPlane) readProposalPermission(
	ctx context.Context, brief briefRecord, work architectureBriefWork,
	basis []*genhighbay.ChangeRevision, snapshot refreshedSnapshot, commitFollowsStart bool,
) (proposalPermission, error) {
	var permission proposalPermission
	if err := work.requireOpen(); err != nil || snapshot.madeFrom == nil {
		return permission, err
	}
	commit := snapshot.madeFrom.projectCommit()
	if commitFollowsStart && brief.Delivery != nil && commit != string(brief.Delivery.Commit) {
		if err := c.checkLaterProposalCommit(ctx, *brief.Delivery, work, commit); err != nil {
			return proposalPermission{}, err
		}
		permission.laterCommit = commit
	}
	c.mu.RLock()
	programs, err := c.proposedPrograms(brief, basis, snapshot)
	c.mu.RUnlock()
	if err != nil {
		return proposalPermission{}, err
	}
	permission.programs = programs
	return permission, c.checkProgramHistories(ctx, programs, commit)
}

// checkProposedPrograms confirms under the card lock that the proposal still
// uses exactly the programs its permission was read for.
func (c *ControlPlane) checkProposedPrograms(
	brief briefRecord, basis []*genhighbay.ChangeRevision, snapshot refreshedSnapshot,
) error {
	programs, err := c.proposedPrograms(brief, basis, snapshot)
	if err != nil {
		return err
	}
	if !maps.Equal(programs, snapshot.permission.programs) {
		return genhighbay.MakeConflict(errors.New("the existing program selected for this request changed while the proposal was checked; open the brief again"))
	}
	return nil
}

// proposedPrograms binds the programs of an evaluated draft to the requests
// that selected them. The caller holds the card lock.
func (c *ControlPlane) proposedPrograms(
	brief briefRecord, basis []*genhighbay.ChangeRevision, snapshot refreshedSnapshot,
) (map[string]proposalProgramGrant, error) {
	var plan proposalProgramLayout
	if snapshot.madeFrom != nil {
		plan.commit = snapshot.madeFrom.projectCommit()
	}
	if eval := snapshot.systemEval; eval != nil {
		plan.locations, plan.newCode, plan.programs = eval.ServiceLocations, eval.NewServiceCode, eval.AdoptedPrograms
	}
	earlier, err := c.earlierProposalPrograms(brief.Owner, basis)
	if err != nil {
		return nil, err
	}
	return c.bindProposalPrograms(brief, earlier.pending, plan)
}

// bindProposalPrograms matches the pending programs in one evaluated design
// to the current request and the programs earlier requests chose.
// A later request may keep an earlier program on the same service. It
// cannot use that choice to place a different command or change its owner.
// The caller holds the card lock, and compares the commits with
// checkProgramHistories without it.
func (c *ControlPlane) bindProposalPrograms(
	brief briefRecord, earlier map[string]proposalProgramGrant, plan proposalProgramLayout,
) (map[string]proposalProgramGrant, error) {
	for _, key := range slices.Sorted(maps.Keys(earlier)) {
		grant := earlier[key]
		location := plan.locations[key]
		_, adopting := plan.programs[key]
		if location.Command != grant.location.Command || location.Implementation != grant.location.Implementation ||
			slices.Contains(plan.newCode, key) && !adopting {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
				"restore the service %s and its selected command %s from the earlier request, then refresh the Story",
				key, grant.location.Command,
			))
		}
	}
	selected := selectedProposalProgram(brief)
	var selectedService string
	if selected != "" {
		for _, key := range slices.Sorted(maps.Keys(plan.locations)) {
			if plan.locations[key].Command != selected {
				continue
			}
			_, adopting := plan.programs[key]
			if slices.Contains(plan.newCode, key) && !adopting {
				continue
			}
			if selectedService != "" {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
					"assign the main package %s selected in Discover to one service, then refresh the Story", selected,
				))
			}
			selectedService = key
		}
		if selectedService == "" {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
				"the proposal must use the main package selected for this request in Discover. Name %s as the service's commandPackage and refresh the Story",
				selected,
			))
		}
	}
	var target adoptionTarget
	if brief.Delivery != nil && brief.Delivery.DesignTarget != nil {
		target = *brief.Delivery.DesignTarget
	}
	if len(plan.programs) > 0 && plan.commit == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"refresh the Story from a committed project before proposing an existing program",
		))
	}
	grants := make(map[string]proposalProgramGrant, len(plan.programs))
	for _, key := range slices.Sorted(maps.Keys(plan.programs)) {
		program := plan.programs[key]
		if grant, inherited := earlier[key]; inherited {
			if grant.location != plan.locations[key] || grant.modulePrefix != program.ModulePrefix ||
				!c.sameProposalProgramModule(grant.target, target) {
				return nil, genhighbay.MakeConflict(errors.New(
					"an earlier request selected its program in a different repository module. Reopen that request and reconcile its design before refreshing this proposal",
				))
			}
			if grant.target.Directory == "" {
				grant.target = target
			}
			grants[key] = grant
			continue
		}
		if selectedService != key {
			return nil, unchosenProposalProgram(brief)
		}
		grants[key] = proposalProgramGrant{
			request:  changeRevision{ChangeID: brief.ChangeID},
			start:    string(brief.Delivery.Commit),
			location: plan.locations[key], modulePrefix: program.ModulePrefix, target: target,
		}
	}
	return grants, nil
}

// readAgreementPrograms reads the decision Agree needs before it takes the
// card lock, so other requests never wait for Git. It is empty for a revision
// that is not a waiting proposal, which confirm then handles.
func (c *ControlPlane) readAgreementPrograms(
	ctx context.Context, owner, changeID, requestRevision string,
) (agreementPrograms, error) {
	c.mu.RLock()
	record, err := c.ownedCardWorkflow(owner, changeID)
	if err != nil {
		c.mu.RUnlock()
		return agreementPrograms{}, err
	}
	selected, err := studioRevisionAt(&record, &requestRevision)
	if err != nil || !selected.isLatest || selected.subjectKind != "proposal" {
		c.mu.RUnlock()
		return agreementPrograms{}, nil
	}
	workflow, err := record.revisionWorkflow(selected.revision)
	if err != nil {
		c.mu.RUnlock()
		return agreementPrograms{}, err
	}
	programs, err := c.bindAgreementPrograms(owner, selected.revision, workflow)
	c.mu.RUnlock()
	if err != nil {
		return agreementPrograms{}, err
	}
	return c.checkAgreementPrograms(ctx, programs, selected.revision)
}

// bindAgreementPrograms finds who chose each existing program a waiting
// proposal changes. The caller holds the card lock, then calls
// checkAgreementPrograms after releasing it.
func (c *ControlPlane) bindAgreementPrograms(
	owner string, revision storedRevision, workflow *evaluationWorkflow,
) (agreementPrograms, error) {
	if workflow == nil || workflow.Services == nil || len(workflow.Services.AdoptedPrograms) == 0 {
		return agreementPrograms{}, nil
	}
	grants, err := c.revisionProgramGrants(owner, revision, workflow.Services)
	if err != nil {
		if !expectedRequestRefusal(err) {
			return agreementPrograms{}, err
		}
		return c.withdrawnAgreementProgram(owner, revision, workflow.Services)
	}
	return agreementPrograms{grants: grants}, nil
}

// withdrawnAgreementProgram names the earlier request whose choice of an
// existing program no longer stands, and what the owner can do about it. The
// caller holds the card lock.
func (c *ControlPlane) withdrawnAgreementProgram(
	owner string, revision storedRevision, services *designeval.ServiceInputs,
) (agreementPrograms, error) {
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return agreementPrograms{}, err
	}
	for _, ref := range changeRevisions(revision.card.BasedOn) {
		record, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return agreementPrograms{}, err
		}
		if !found || record.owner != owner {
			continue
		}
		state, err := record.earlierRequestState(ref)
		if err != nil {
			return agreementPrograms{}, err
		}
		if programPredecessorStanding(builds, ref, state) != programWithdrawn {
			continue
		}
		brief, found, err := c.cards.loadBrief(ref.ChangeID)
		if err != nil {
			return agreementPrograms{}, err
		}
		command := selectedProposalProgram(brief)
		if !found || brief.Owner != owner || command == "" {
			continue
		}
		adopts := false
		for key := range services.AdoptedPrograms {
			adopts = adopts || services.Locations[key].Command == command
		}
		if !adopts {
			continue
		}
		if agreed, ok := state.AsAgreed(); ok && slices.Contains(
			builds.SetAside, buildAgreement{ChangeID: ref.ChangeID, RequestRevision: agreed.AgreedRevision},
		) {
			return agreementPrograms{
				request:     ref.ChangeID,
				ownerActs:   true,
				refusal:     fmt.Sprintf("To change the existing program %s, resume “%s”, which you set aside.", command, record.card.Summary),
				pageRefusal: fmt.Sprintf("To change %s, resume the request you set aside.", command),
			}, nil
		}
		return agreementPrograms{
			request: ref.ChangeID,
			refusal: fmt.Sprintf(
				"This proposal changes the existing program %s as “%s” chose it, but that request was revised after this design.",
				command, record.latest().card.Summary,
			),
			pageRefusal: fmt.Sprintf(
				"This proposal changes %s, but the request that chose it was revised after this design.", command,
			),
		}, nil
	}
	return agreementPrograms{refusal: "This proposal changes an existing program that no current request chose."}, nil
}

// checkAgreementPrograms compares the bound programs with Git. The caller
// must not hold the card lock.
func (c *ControlPlane) checkAgreementPrograms(
	ctx context.Context, programs agreementPrograms, revision storedRevision,
) (agreementPrograms, error) {
	for _, key := range slices.Sorted(maps.Keys(programs.grants)) {
		grant := programs.grants[key]
		related, err := c.programOnOneHistory(ctx, grant.target, grant.start, grant.proposed, revision.madeFrom.projectCommit())
		switch {
		case err != nil && !expectedRequestRefusal(err):
			return agreementPrograms{}, err
		case err != nil:
			programs.refusal = fmt.Sprintf("Highbay could not check the existing program this proposal changes: %v.", err)
			return programs, nil
		case !related:
			unrelated, err := c.unrelatedAgreementProgram(ctx, grant, revision)
			unrelated.grants = programs.grants
			return unrelated, err
		}
	}
	return programs, nil
}

// unrelatedAgreementProgram explains a program whose request started again on
// an unrelated branch. During setup, the owner can start that request again
// from any branch that contains the proposal's commit. The page shows the
// message until then, including after the owner switches branches, so it never
// says to switch. The caller must not hold the card lock.
func (c *ControlPlane) unrelatedAgreementProgram(
	ctx context.Context, grant proposalProgramGrant, revision storedRevision,
) (agreementPrograms, error) {
	c.mu.RLock()
	chooser, found, err := c.cards.loadWorkflow(grant.request.ChangeID)
	established, setupErr := c.firstUseEnded(ctx)
	c.mu.RUnlock()
	if err := errors.Join(err, setupErr); err != nil {
		return agreementPrograms{}, err
	}
	if !found {
		return agreementPrograms{}, fmt.Errorf("read the request %s that chose an existing program", grant.request.ChangeID)
	}
	command, used := grant.location.Command, revision.madeFrom.projectCommit()[:7]
	programs := agreementPrograms{request: grant.request.ChangeID, ownerActs: !established}
	source, page := "its request", "This request was started again on an unrelated branch."
	next := fmt.Sprintf("To change %s, start it again from a branch that contains this proposal's commit.", command)
	if programs.request != revision.card.ChangeID {
		source = fmt.Sprintf("the request that chose it, “%s”,", chooser.latest().card.Summary)
		page = fmt.Sprintf("The request that chose %s was started again on an unrelated branch.", command)
		next = "Open it, then start it again from a branch that contains this proposal's commit."
	}
	programs.refusal = fmt.Sprintf(
		"This proposal changes the existing program %s at commit %s, but %s now starts from commit %s on an unrelated branch.",
		command, used, source, grant.start[:7],
	)
	if !established {
		programs.refusal += fmt.Sprintf(" Start that request again from a branch that contains commit %s.", used)
		programs.pageRefusal = page + " " + next
	}
	return programs, nil
}

// blocker reports why the owner cannot agree, or nil.
func (programs agreementPrograms) blocker() *genhighbay.StudioAgreementBlocker {
	if programs.refusal == "" {
		return nil
	}
	blocker := &genhighbay.StudioAgreementBlocker{
		Kind: "existing_program", Message: cmp.Or(programs.pageRefusal, programs.refusal),
	}
	if programs.request != "" {
		blocker.TargetKey = &programs.request
	}
	return blocker
}

// ownerStep is the step the workspace asks the owner for, or empty. It stays
// empty while the team still owes the proposal a repair or a check, because
// the proposal page shows that work first.
func (programs agreementPrograms) ownerStep(readiness *genhighbay.StudioAgreementReadiness) string {
	if !programs.ownerActs || slices.ContainsFunc(readiness.Blockers, func(blocker *genhighbay.StudioAgreementBlocker) bool {
		return blocker.Kind != "existing_program" && blocker.Kind != "architecture_choice"
	}) {
		return ""
	}
	return programs.refusal
}

// shows reports whether the owner can review the existing program of service.
func (programs agreementPrograms) shows(service string) bool {
	_, granted := programs.grants[service]
	return granted && programs.refusal == ""
}

// admit accepts Agree only when current, bound under the card lock, holds
// exactly the choices these programs were checked for.
func (programs agreementPrograms) admit(current agreementPrograms) error {
	if current.refusal != "" {
		return genhighbay.MakeUnprocessable(errors.New(current.refusal))
	}
	if !maps.Equal(programs.grants, current.grants) {
		return genhighbay.MakeConflict(errors.New("the existing program chosen for this proposal changed while Highbay checked it; reopen the proposal before agreeing"))
	}
	if programs.refusal != "" {
		return genhighbay.MakeUnprocessable(errors.New(programs.refusal))
	}
	return nil
}

// checkProgramHistories refuses a draft whose existing programs were chosen
// on another history. It reads Git, so the caller must not hold the card lock.
func (c *ControlPlane) checkProgramHistories(
	ctx context.Context, grants map[string]proposalProgramGrant, used string,
) error {
	for _, key := range slices.Sorted(maps.Keys(grants)) {
		grant := grants[key]
		related, err := c.programOnOneHistory(ctx, grant.target, grant.start, grant.proposed, used)
		if err != nil {
			return err
		}
		if !related {
			return unrelatedProgramHistory()
		}
	}
	return nil
}

// unrelatedProgramHistory tells the Architect where the draft can use the program.
func unrelatedProgramHistory() error {
	return genhighbay.MakeUnprocessable(errors.New("the existing program was selected on an unrelated project history. Switch back to a branch that contains the commit where it was selected"))
}

// programOnOneHistory keeps a program's permission on the history where the
// owner gave it. The request's Start, the earlier proposal that carried the
// choice, when there is one, and the commit that uses it must all be on one
// line: the project can move on, or the owner can Start again later. Every
// pair is compared, because two diverging branches both contain the older
// commit they left.
func (c *ControlPlane) programOnOneHistory(
	ctx context.Context, target adoptionTarget, start, proposed, used string,
) (bool, error) {
	commits := []string{start, used}
	if proposed != "" {
		commits = append(commits, proposed)
	}
	slices.Sort(commits)
	commits = slices.Compact(commits)
	if len(commits) == 1 {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	var saved *adoptionTarget
	if target.Directory != "" {
		saved = &target
	}
	repo, _, err := c.resolveRevisionRepository(ctx, saved, used)
	if err != nil {
		return false, err
	}
	for i, first := range commits {
		for _, second := range commits[i+1:] {
			related, err := onOneHistory(ctx, repo, first, second)
			if err != nil || !related {
				return false, err
			}
		}
	}
	return true, nil
}

// checkBuildProgramHistory refuses to build revision on commit when it changes
// an existing program and the owner reviewed that program on an unrelated
// history. Matching files do not show that the owner reviewed this project.
// Every caller checks before it saves commit as a build target, because a
// saved target keeps its commit through each retry. nextStep tells the owner how
// to continue from the reviewed commit, which the refusal names. When Git cannot
// be read, the caller's span records the failure and the owner can retry.
func checkBuildProgramHistory(
	ctx context.Context, repo string, revision storedRevision, commit, nextStep string,
) error {
	reviewed := reviewedProgramCommit(revision)
	if reviewed == "" || reviewed == commit {
		return nil
	}
	related, err := onOneHistory(ctx, repo, reviewed, commit)
	if err != nil {
		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, "compare the existing program's history")
		return genhighbay.MakeUnavailable(err)
	}
	if related {
		return nil
	}
	return genhighbay.MakeConflict(fmt.Errorf(
		"This agreement changes an existing program that you reviewed at commit %s, on an unrelated project history. %s", reviewed, nextStep,
	))
}

// reviewedProgramCommit returns the project commit at which the owner reviewed
// the existing programs revision changes, or "" when it changes none.
func reviewedProgramCommit(revision storedRevision) string {
	if revision.systemEval == nil || len(revision.systemEval.AdoptedPrograms) == 0 || revision.madeFrom == nil {
		return ""
	}
	return revision.madeFrom.projectCommit()
}

// onOneHistory reports whether one of two saved commits contains the other.
func onOneHistory(ctx context.Context, repo, first, second string) (bool, error) {
	contained, err := savedCommitInHistory(ctx, repo, first, second)
	if err != nil || contained {
		return contained, err
	}
	return savedCommitInHistory(ctx, repo, second, first)
}

// sameProposalProgramModule compares two explicit Discover workspace bindings.
// A brief without one uses the project bound to its Change Card store. File
// reads check that binding and any explicit target against the open directory.
func (c *ControlPlane) sameProposalProgramModule(first, second adoptionTarget) bool {
	return first.Directory == "" || second.Directory == "" ||
		first.Module == second.Module && c.sameAdoptionWorkspace(first, second)
}

// earlierProposalPrograms opens only exact, still-usable or merged references in BasedOn.
// The earlier brief's choice is fixed once its Change Card is published. The
// chosen command must also be present in that exact revision's workflow.
func (c *ControlPlane) earlierProposalPrograms(
	owner string, basis []*genhighbay.ChangeRevision,
) (earlierPrograms, error) {
	if len(basis) == 0 {
		return earlierPrograms{}, nil
	}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return earlierPrograms{}, err
	}
	grants := make(map[string]proposalProgramGrant)
	merged := make(map[string]proposalProgramGrant)
	for _, ref := range changeRevisions(basis) {
		record, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return earlierPrograms{}, err
		}
		if !found || record.owner != owner {
			continue
		}
		state, err := record.earlierRequestState(ref)
		if err != nil {
			return earlierPrograms{}, err
		}
		standing := programPredecessorStanding(builds, ref, state)
		if standing == programWithdrawn {
			continue
		}
		brief, found, err := c.cards.loadBrief(ref.ChangeID)
		if err != nil {
			return earlierPrograms{}, err
		}
		if !found || brief.Owner != owner || selectedProposalProgram(brief) == "" {
			continue
		}
		key, grant, err := record.earlierProgramGrant(ref, brief)
		if err != nil {
			return earlierPrograms{}, err
		}
		if key == "" {
			continue
		}
		if standing == programMerged {
			merged[key] = grant
			continue
		}
		if prior, exists := grants[key]; exists {
			if prior.location != grant.location || prior.modulePrefix != grant.modulePrefix ||
				!c.sameProposalProgramModule(prior.target, grant.target) {
				return earlierPrograms{}, genhighbay.MakeConflict(errors.New(
					"the earlier requests place the same service in different commands or modules. Reconcile their designs before refreshing this proposal",
				))
			}
			if prior.target.Directory != "" || grant.target.Directory == "" {
				continue
			}
		}
		grants[key] = grant
	}
	return earlierPrograms{pending: grants, merged: merged}, nil
}

// earlierProgramGrant finds only the program that this request selected.
// Programs inherited by its workflow do not pass this brief's choice check.
func (record storedChangeCard) earlierProgramGrant(
	ref changeRevision, brief briefRecord,
) (string, proposalProgramGrant, error) {
	revision, found, err := record.revisionMetadataAt(ref.RequestRevision)
	if err != nil || !found || revision.madeFrom == nil {
		return "", proposalProgramGrant{}, err
	}
	workflow, err := record.revisionWorkflow(revision)
	if err != nil || workflow == nil || workflow.Services == nil {
		return "", proposalProgramGrant{}, err
	}
	selected := selectedProposalProgram(brief)
	for key, program := range workflow.Services.AdoptedPrograms {
		location := workflow.Services.Locations[key]
		if location.Command != selected {
			continue
		}
		grant := proposalProgramGrant{
			request:  ref,
			start:    string(brief.Delivery.Commit),
			proposed: revision.madeFrom.projectCommit(),
			location: location, modulePrefix: program.ModulePrefix,
		}
		if brief.Delivery.DesignTarget != nil {
			grant.target = *brief.Delivery.DesignTarget
		}
		return key, grant, nil
	}
	return "", proposalProgramGrant{}, nil
}

// programPredecessorStanding reports whether the exact proposal ref still
// gives a later one its program. It follows a confirmation that kept that
// proposal's commitments.
func programPredecessorStanding(
	builds projectBuilds, ref changeRevision, state genhighbay.EarlierRequestState,
) programStanding {
	agreement := buildAgreement(ref)
	if agreed, ok := state.AsAgreed(); ok {
		agreement.RequestRevision = agreed.AgreedRevision
	} else if _, proposed := state.AsProposal(); !proposed {
		return programWithdrawn
	}
	for _, finished := range builds.Finished {
		if target := finished.mergedTarget(); target != nil &&
			(slices.Contains(target.Agreements, buildAgreement(ref)) || slices.Contains(target.Agreements, agreement)) {
			return programMerged
		}
	}
	if slices.Contains(builds.SetAside, buildAgreement(ref)) || slices.Contains(builds.SetAside, agreement) {
		return programWithdrawn
	}
	return programPending
}

// selectedProposalProgram returns only an explicit choice of an existing main.
func selectedProposalProgram(brief briefRecord) string {
	if brief.Delivery != nil && brief.Delivery.Service != nil {
		if existing, ok := brief.Delivery.Service.AsExisting(); ok {
			return existing.PackageDir
		}
	}
	return ""
}

// adoptsSelectedProgram reports a design that adopts the existing main chosen
// for brief, rather than one an earlier request chose.
func adoptsSelectedProgram(brief briefRecord, eval *designeval.SystemEvaluation) bool {
	selected := selectedProposalProgram(brief)
	if selected == "" || eval == nil {
		return false
	}
	for key := range eval.AdoptedPrograms {
		if eval.ServiceLocations[key].Command == selected {
			return true
		}
	}
	return false
}

// unchosenProposalProgram tells the Architect how to repair an unowned adoption.
func unchosenProposalProgram(brief briefRecord) error {
	if selectedProposalProgram(brief) != "" {
		return genhighbay.MakeUnprocessable(errors.New(
			"the proposal must use the main package selected for this request in Discover. Name a free commandPackage for any additional service",
		))
	}
	if brief.Delivery != nil && brief.Delivery.Service != nil {
		return genhighbay.MakeUnprocessable(errors.New(
			"this request adds a new service. Name a free commandPackage and refresh the Story",
		))
	}
	return genhighbay.MakeUnprocessable(errors.New(
		"this request did not select an existing main package. Use an already linked service or name a free commandPackage, then refresh the Story",
	))
}
