// This file reopens checks for the saved result of a no-service merge.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// RunChecksAgain starts a checks-only build at the checked-out project commit
// and retains the earlier merge under its original target. Once the build is
// saved, its setup runs even when the save could not finish (a failed flush,
// or files of the build it closed that Highbay couldn't remove), and every
// later failure is a fault that says what took effect, so the page reads the
// build again. That includes another action, such as Add to build, replacing
// the new build's target before Highbay read it back: run_checks_again
// declares no target_changed.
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
	workspace, repo, prefix, err := c.boundBuildRepository(work)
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
	var merge *buildMerge
	if current := state.Current; current != nil {
		taking, merge, err = c.startedBuildAt(work, principal.ID, heldBuild{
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
	if c.storedEvaluator() {
		return nil, genhighbay.MakeConflict(errors.New(
			"This project uses a stored evaluator. To use written tests, run highbay verification remove, restart Highbay, and select Run checks again.",
		))
	}
	// A merge Git already shows offers and refuses targets as recording it will.
	placed := state.withObservedMerge(merge)
	var original *buildTarget
	for finished, target := range placed.landedTargets {
		if target.ID != string(p.TargetID) {
			continue
		}
		if err := c.checkLandedTarget(work, principal.ID, repo, finished, target); err != nil {
			return nil, checksAgainRefusal(work, err)
		}
		original = target
		break
	}
	if original == nil {
		for _, finished := range placed.Finished {
			for _, target := range finished.Targets {
				if target.ID == string(p.TargetID) {
					return nil, genhighbay.MakeConflict(errChecksAgainIneligible)
				}
			}
		}
		if current := placed.Current; current != nil {
			if target := current.newestAcceptedTarget(); target != nil && target.ID == string(p.TargetID) {
				return nil, genhighbay.MakeConflict(errChecksAgainIneligible)
			}
		}
		return nil, genhighbay.MakeNotFound(errors.New("No eligible merged target has this ID."))
	}
	// These inputs belong to the new Tester assignment. Check the historical
	// design and the exact checkout before saving a build that needs them.
	if _, err := c.cards.readAuthoredDesign(work, original.DesignCommit); err != nil {
		return nil, checksAgainRefusal(work, err)
	}
	if _, err := writtenCandidateLayoutAt(work, repo, prefix, commit, commit); err != nil {
		var layout *layoutRefusal
		if errors.As(err, &layout) {
			return nil, genhighbay.MakeConflict(fmt.Errorf(
				"The checked-out commit cannot run written tests (%s). Restore the required files or check out a commit that has them, then select Run checks again.",
				layout.missing,
			))
		}
		return nil, checksAgainRefusal(work, err)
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
	saved, saveErr := c.saveChecksOnlyBuild(work, state, merge, original, principal.ID, repo, branch, commit, number)
	if !savePublished(saveErr) {
		return nil, saveErr
	}
	end := c.prepareInitialBuildTarget(work, team, saved, workspace, repo)
	release()
	progress, err := c.startPreparedBuildWorkers(accepted, team, saved.AttemptID, end)
	if saveErr != nil {
		return nil, buildEffectFault(accepted, saveErr,
			"Highbay opened a checks-only build for these changes, but "+publishedSaveCaveat(saveErr)+".")
	}
	var changed *genhighbay.BuildTargetChanged
	if errors.As(err, &changed) {
		return nil, buildEffectFault(accepted, err,
			"Highbay opened a checks-only build for these changes, but another action changed it before Highbay read it back.")
	}
	return progress, err
}

// checksAgainRefusal distinguishes a known ineligible target or agreement
// from a failure to read the saved evidence.
func checksAgainRefusal(ctx context.Context, err error) error {
	if checksAgainConflict(err) {
		return genhighbay.MakeConflict(err)
	}
	recordChecksAgainEvidenceError(ctx, err)
	return genhighbay.MakeUnavailable(errors.New("Highbay could not read the saved inputs for this merged target."))
}

// checksAgainRequestIDs identifies the exact requests Workspace needs to
// decide whether older landed targets can start fresh checks. Targets with
// a known decision and targets that ran fresh checks need no request read.
func (state projectBuilds) checksAgainRequestIDs() map[string]struct{} {
	var runIDs map[string]struct{}
	for build, target := range state.landedTargets {
		if build.checksAgainDecision(target) == nil {
			if runIDs == nil {
				runIDs = make(map[string]struct{})
			}
			runIDs[build.Merge.RunID] = struct{}{}
		}
	}
	return runIDs
}

// checksAgainDecision uses the landed target and its saved facts to decide
// whether fresh checks can start. A target created by Run checks again cannot
// itself be rerun. A nil decision needs the exact earlier verification request.
func (build finishedBuild) checksAgainDecision(target *buildTarget) *bool {
	if target.Cause == buildTargetCheckAgain {
		checksOnly := false
		return &checksOnly
	}
	if build.Merge.ChecksOnly != nil {
		return build.Merge.ChecksOnly
	}
	// The last saved target used the closing build's mode. A later pending
	// target, if any, would appear after all the published targets.
	if build.Targets[len(build.Targets)-1].ID == target.ID {
		checksOnly := build.ChecksOnly
		return &checksOnly
	}
	return nil
}

// mergeForRun retains the result Git took after the caller has proved that the
// run belongs to the build and passed. Record the checks decision while the
// published target's generated base is still available.
func (build buildFile) mergeForRun(run verifyrun.Run) *buildMerge {
	req := run.Request
	checksOnly := false
	merge := &buildMerge{TargetID: req.StoryContext.TargetID, RunID: req.RunID, ChecksOnly: &checksOnly}
	for _, target := range build.Targets {
		if target.ID != merge.TargetID {
			continue
		}
		if !checksAgainReportMatches(req, run.State) {
			break
		}
		if req.Plan.Tests == verify.TestsWritten && target.BaseCommit == req.Plan.BaseCommit {
			mode := verifiedChecksOnly(&target.buildTarget, req)
			checksOnly = mode != nil && *mode
		} else if req.Plan.Tests == verify.TestsEvaluator && len(build.Targets) == 1 {
			// With one published target the saved mode belongs to this run.
			checksOnly = build.TestWriterOnly
		}
		break
	}
	return merge
}

// verifiedChecksOnly identifies what the accepted written-test run checked.
// With no service changes the published candidate is the generated base.
// Every service assembly writes a new child commit, even for an unchanged
// tree. The accepted plan records the exact generated base of its target.
func verifiedChecksOnly(target *buildTarget, req verifyrun.Request) *bool {
	story, plan := req.StoryContext, req.Plan
	if story.State != verifyrun.StoryRecorded || story.TargetID != target.ID || story.BaseGeneration == nil ||
		req.ReplaysRunID != "" || plan.Tests != verify.TestsWritten ||
		!commitIDPattern.MatchString(plan.BaseCommit) || !commitIDPattern.MatchString(plan.CandidateCommit) ||
		!commitIDPattern.MatchString(plan.SuiteCommit) || len(story.Agreements) != len(target.Agreements) {
		return nil
	}
	last := target.Agreements[len(target.Agreements)-1]
	if req.ChangeID != last.ChangeID || plan.RequestRevision != last.RequestRevision {
		return nil
	}
	for i, agreement := range target.Agreements {
		saved := story.Agreements[i]
		if saved.ChangeID != agreement.ChangeID || saved.RequestRevision != agreement.RequestRevision {
			return nil
		}
	}
	checksOnly := plan.BaseCommit == plan.CandidateCommit
	if checksOnly && len(story.CheckedServices) != 0 {
		return nil
	}
	return &checksOnly
}

// saveChecksOnlyBuild compares the exact checkout and previous build before
// saving a new numbered build whose generated base is the current commit. A
// save that failed before publishing the record is unavailable: it saved
// nothing. A published save returns saved with the save's own error.
func (c *ControlPlane) saveChecksOnlyBuild(
	ctx context.Context, observed projectBuilds, merge *buildMerge,
	original *buildTarget, owner, repo, branch, commit string, number int,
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
	agreements := original.Agreements
	last := agreements[len(agreements)-1]
	revision, err := c.checksAgainAgreements(original, func(agreement buildAgreement) (storedChangeCard, storedRevision, error) {
		return c.loadChecksAgainAgreement(owner, agreement)
	})
	if err != nil {
		return buildFile{}, checksAgainRefusal(ctx, err)
	}
	if err := checkProjectCheckout(ctx, repo, branch, commit); err != nil {
		return buildFile{}, err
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
		AttemptID: id, BaseCommits: map[int]string{0: commit}, AssembledCommit: commit,
	}
	if state.Current != nil {
		state.finishCurrentBuild(merge)
	}
	state.Current = &saved
	err = c.cards.saveProjectBuilds(state)
	if !savePublished(err) {
		return buildFile{}, genhighbay.MakeUnavailable(err)
	}
	return saved, err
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
