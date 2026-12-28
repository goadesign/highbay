// This file binds a proposed service's existing command to the request that selected it.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
)

// proposalProgramLayout is the committed service layout a proposal evaluates.
type proposalProgramLayout struct {
	commit    string
	locations map[string]importguard.ServiceLocation
	newCode   []string
	programs  map[string]designeval.AdoptedProgram
}

// proposalProgramGrant ties a service's command to a saved request's choice.
// An earlier grant names the exact revision that carried the choice and that
// revision's project commit. The current request's grant names its Start
// commit. The proposal presenting the command owns the commit used to review
// its files.
type proposalProgramGrant struct {
	request      changeRevision
	commit       string
	location     importguard.ServiceLocation
	modulePrefix string
	target       adoptionTarget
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
	return permission, checkProgramHistories(ctx, programs, commit)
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
	return c.bindProposalPrograms(brief, basis, plan)
}

// bindProposalPrograms matches the pending programs in one evaluated design
// to the current request and the exact earlier revisions in that design.
// A later request may keep an earlier program on the same service. It
// cannot use that choice to place a different command or change its owner.
// The caller holds the card lock, and compares the commits with
// checkProgramHistories without it.
func (c *ControlPlane) bindProposalPrograms(
	brief briefRecord, basis []*genhighbay.ChangeRevision, plan proposalProgramLayout,
) (map[string]proposalProgramGrant, error) {
	earlier, err := c.earlierProposalPrograms(brief.Owner, basis)
	if err != nil {
		return nil, err
	}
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
			commit:   string(brief.Delivery.Commit),
			location: plan.locations[key], modulePrefix: program.ModulePrefix, target: target,
		}
	}
	return grants, nil
}

// checkProgramHistories checks every granted program against the commit that
// uses it. It reads Git, so the caller must not hold the card lock.
func checkProgramHistories(ctx context.Context, grants map[string]proposalProgramGrant, used string) error {
	for _, key := range slices.Sorted(maps.Keys(grants)) {
		if err := checkProgramHistory(ctx, grants[key].target, grants[key].commit, used); err != nil {
			return err
		}
	}
	return nil
}

// checkProgramHistory keeps a program's permission on the history where the
// owner gave it. The commit it was given at and the commit that uses it must be
// on one line: the project can move on, or the owner can Start again later.
func checkProgramHistory(ctx context.Context, target adoptionTarget, given, used string) error {
	if given == used {
		return nil
	}
	unrelated := genhighbay.MakeUnprocessable(errors.New("the existing program was selected on an unrelated project history. Switch back to a branch that contains the commit where it was selected"))
	if target.Directory == "" {
		return unrelated
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(ctx, target.Directory)
	if err != nil {
		return err
	}
	related, err := onOneHistory(ctx, repo, given, used)
	if err != nil || related {
		return err
	}
	return unrelated
}

// checkBuildProgramHistory refuses to build revision on commit when it changes
// an existing program and the owner reviewed that program on an unrelated
// history. Matching files do not show that the owner reviewed this project.
// Every caller checks before it saves commit as a build target, because a
// saved target keeps its commit through each retry. nextStep tells the owner how
// to continue from the reviewed commit, which the refusal names.
func checkBuildProgramHistory(
	ctx context.Context, repo string, revision storedRevision, commit, nextStep string,
) error {
	reviewed := reviewedProgramCommit(revision)
	if reviewed == "" || reviewed == commit {
		return nil
	}
	related, err := onOneHistory(ctx, repo, reviewed, commit)
	if err != nil || related {
		return err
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

// earlierProposalPrograms opens only exact, still-usable references in BasedOn.
// The earlier brief's choice is fixed once its Change Card is published. The
// chosen command must also be present in that exact revision's workflow.
func (c *ControlPlane) earlierProposalPrograms(
	owner string, basis []*genhighbay.ChangeRevision,
) (map[string]proposalProgramGrant, error) {
	if len(basis) == 0 {
		return nil, nil
	}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, err
	}
	grants := make(map[string]proposalProgramGrant)
	for _, ref := range changeRevisions(basis) {
		record, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return nil, err
		}
		if !found || record.owner != owner {
			continue
		}
		state, err := record.earlierRequestState(ref)
		if err != nil {
			return nil, err
		}
		if !usableProgramPredecessor(builds, ref, state) {
			continue
		}
		brief, found, err := c.cards.loadBrief(ref.ChangeID)
		if err != nil {
			return nil, err
		}
		if !found || brief.Owner != owner || selectedProposalProgram(brief) == "" {
			continue
		}
		key, grant, err := record.earlierProgramGrant(ref, brief)
		if err != nil {
			return nil, err
		}
		if key == "" {
			continue
		}
		if prior, exists := grants[key]; exists {
			if prior.location != grant.location || prior.modulePrefix != grant.modulePrefix ||
				!c.sameProposalProgramModule(prior.target, grant.target) {
				return nil, genhighbay.MakeConflict(errors.New(
					"the earlier requests place the same service in different commands or modules. Reconcile their designs before refreshing this proposal",
				))
			}
			if prior.target.Directory != "" || grant.target.Directory == "" {
				continue
			}
		}
		grants[key] = grant
	}
	return grants, nil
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
			commit:   revision.madeFrom.projectCommit(),
			location: location, modulePrefix: program.ModulePrefix,
		}
		if brief.Delivery.DesignTarget != nil {
			grant.target = *brief.Delivery.DesignTarget
		}
		return key, grant, nil
	}
	return "", proposalProgramGrant{}, nil
}

// usableProgramPredecessor excludes merged or set-aside choices, including a
// confirmation that kept the commitments of the exact included proposal.
func usableProgramPredecessor(builds projectBuilds, ref changeRevision, state genhighbay.EarlierRequestState) bool {
	agreement := buildAgreement(ref)
	if agreed, ok := state.AsAgreed(); ok {
		agreement.RequestRevision = agreed.AgreedRevision
	} else if _, proposed := state.AsProposal(); !proposed {
		return false
	}
	if slices.Contains(builds.SetAside, buildAgreement(ref)) || slices.Contains(builds.SetAside, agreement) {
		return false
	}
	for _, finished := range builds.Finished {
		if target := finished.mergedTarget(); target != nil &&
			(slices.Contains(target.Agreements, buildAgreement(ref)) || slices.Contains(target.Agreements, agreement)) {
			return false
		}
	}
	return true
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
