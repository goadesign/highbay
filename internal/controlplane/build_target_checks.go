// This file reopens checks for the saved result of a no-service merge.
package controlplane

import (
	"context"
	"errors"
	"maps"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// RunChecksAgain starts a checks-only build at the checked-out project commit
// and retains the earlier merge under its original target.
func (c *ControlPlane) RunChecksAgain(
	ctx context.Context, p *genhighbay.RunChecksAgainPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	work, cancel := c.buildStartDeadline(accepted)
	defer cancel()
	release, err := c.holdTargetCopies(work)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	defer release()
	workspace := c.currentWorkspaceDir()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	branch, commit, err := projectCheckout(work, repo)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	c.mu.RUnlock()
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	var taking *genhighbay.StartedBuild
	if current := state.Current; current != nil {
		taking, err = c.startedBuildAt(work, principal.ID, heldBuild{
			file: *current, storedEvaluator: c.storedEvaluator(),
		}, commit)
		if errors.Is(err, errBuildRunsUnreadable) {
			return nil, genhighbay.MakeConflict(errors.New(unreadableVerificationRecovery))
		}
		if err != nil {
			return nil, genhighbay.MakeUnavailable(err)
		}
	}
	if isOpenTarget(taking) {
		return nil, genhighbay.MakeConflict(errors.New("Finish the open build before running these checks again."))
	}
	var original *genhighbay.BuildTarget
	for _, target := range checkableMerges(state, taking) {
		if target.ID == p.TargetID {
			original = target
			break
		}
	}
	if original == nil {
		for _, finished := range state.Finished {
			for _, target := range finished.Targets {
				if target.ID == string(p.TargetID) {
					return nil, checksAgainIneligible()
				}
			}
		}
		if current := state.Current; current != nil {
			if target := current.newestAcceptedTarget(); target != nil && target.ID == string(p.TargetID) {
				return nil, checksAgainIneligible()
			}
		}
		return nil, genhighbay.MakeNotFound(errors.New("No eligible merged target has this ID."))
	}
	last := 0
	if len(state.Finished) > 0 {
		last = state.Finished[len(state.Finished)-1].Number
	}
	if state.Current != nil {
		last = state.Current.Number
	}
	number, err := testwriter.NextNumber(work, workspace, last)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	saved, err := c.saveChecksOnlyBuild(work, state, taking, original, repo, branch, commit, number)
	if err != nil {
		return nil, err
	}
	prepareErr := c.prepareInitialBuildTarget(work, team, saved, workspace, repo)
	release()
	return c.startPreparedBuildWorkers(accepted, team, saved.AttemptID, prepareErr)
}

// checksAgainIneligible names the required kind of merge when the target is known.
func checksAgainIneligible() error {
	return genhighbay.MakeConflict(errors.New("Run checks again requires an earlier merged target whose agreements changed no service."))
}

// checkableMerges derives the exact targets a caller may check again.
func checkableMerges(state projectBuilds, taking *genhighbay.StartedBuild) []*genhighbay.BuildTarget {
	targets := []*genhighbay.BuildTarget{}
	if isOpenTarget(taking) {
		return targets
	}
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil && build.ChecksOnly {
			if target.Cause != buildTargetCheckAgain {
				targets = append(targets, buildTargetResult(target))
			}
		}
	}
	if current := state.Current; current != nil && current.TestWriterOnly && taking != nil && taking.Taking.Kind() == genhighbay.BuildDispositionKindMerged {
		if target := current.newestAcceptedTarget(); target != nil && target.Cause != buildTargetCheckAgain {
			targets = append(targets, buildTargetResult(target))
		}
	}
	return targets
}

// saveChecksOnlyBuild compares the exact checkout and previous build before
// saving a new numbered build whose generated base is the current commit.
func (c *ControlPlane) saveChecksOnlyBuild(
	ctx context.Context, observed projectBuilds, taking *genhighbay.StartedBuild,
	original *genhighbay.BuildTarget, repo, branch, commit string, number int,
) (buildFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	if (state.Current == nil) != (observed.Current == nil) || state.Current != nil &&
		(state.Current.Number != observed.Current.Number || !sameAcceptedTarget(*state.Current, *observed.Current)) {
		return buildFile{}, genhighbay.MakeConflict(errors.New("Another build opened while preparing these checks."))
	}
	if err := checkProjectCheckout(ctx, repo, branch, commit); err != nil {
		return buildFile{}, err
	}
	agreements := buildAgreements(original.Agreements)
	last := agreements[len(agreements)-1]
	_, revision, err := c.agreementRevision(last)
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	id, err := newStudioAttemptID()
	if err != nil {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	target := buildTarget{
		ID: id, Agreements: agreements, DesignCommit: revision.designCommit,
		ProjectBranch: branch, ProjectCommit: commit, Cause: buildTargetCheckAgain,
	}
	saved := buildFile{
		ChangeID: last.ChangeID, RequestRevision: last.RequestRevision, Number: number, StartedAt: time.Now().UTC(),
		Targets: []publishedBuildTarget{{buildTarget: target, BaseCommit: commit}}, TargetSetup: buildTargetSetup{State: "preparing", Step: "prepare_base"},
		Base: commit, DesignCommit: revision.designCommit, MadeFrom: *revision.madeFrom, DesignDeps: maps.Clone(revision.designDeps),
		Stories: cloneStorySummaries(revision.stories), Answers: confirmedAnswers(revision.card),
		Examples: append([]*genhighbay.AcceptanceExample{}, revision.card.Examples...), PreservedBehaviors: append([]string{}, revision.card.PreservedBehaviors...),
		Roles: buildRolesTestWriterOnly, TestWriter: testWriterAssignment{State: testsAssigned}, TestWriterOnly: true,
		StudioBuild: true, AttemptID: id, BaseCommits: map[int]string{0: commit}, AssembledCommit: commit,
	}
	if state.Current != nil {
		state.finishCurrentBuild(observedBuildMerge(taking.Taking))
	}
	state.Current = &saved
	return saved, c.cards.saveProjectBuilds(state)
}

// checksCurrentProject requires the exact project commit accepted when the
// owner reopened a completed check, without imposing new Builder work.
func (saved buildFile) checksCurrentProject(candidate string) bool {
	target := saved.newestAcceptedTarget()
	return target != nil && target.Cause == buildTargetCheckAgain && saved.TestWriterOnly &&
		target.ProjectCommit == candidate && saved.AssembledCommit == candidate
}

// sameAcceptedTarget compares the identity held by two reads of one build.
func sameAcceptedTarget(a, b buildFile) bool {
	x, y := a.newestAcceptedTarget(), b.newestAcceptedTarget()
	if x == nil || y == nil {
		return x == y
	}
	return x.ID == y.ID
}
