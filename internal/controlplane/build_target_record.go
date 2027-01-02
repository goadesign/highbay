// This file records the immutable inputs to each target of a numbered build.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// changeRevision names an exact saved version of a Change Card.
	changeRevision struct {
		ChangeID        string `json:"change_id"`
		RequestRevision string `json:"request_revision"`
	}

	// buildAgreement pins a confirmed revision included in a build target.
	buildAgreement changeRevision

	// buildTarget pins the inputs before Highbay moves any build branch.
	buildTarget struct {
		ID            string           `json:"id"`
		Agreements    []buildAgreement `json:"agreements"`
		DesignCommit  string           `json:"design_commit"`
		ProjectCommit string           `json:"project_commit"`
		ProjectBranch string           `json:"project_branch,omitempty"`
		Cause         buildTargetCause `json:"cause"`
	}

	// publishedBuildTarget records the generated commit workers can check out.
	publishedBuildTarget struct {
		buildTarget
		BaseCommit string `json:"base_commit"`
		// UsesExistingSuite selects the project suite at BaseCommit when
		// the agreed changes need no newly written tests.
		UsesExistingSuite bool `json:"uses_existing_suite,omitempty"`
	}

	// buildTargetTransition records the next accepted target before Git writes.
	// Its predecessor may itself still be preparing when this target is accepted.
	buildTargetTransition struct {
		buildTarget
		PredecessorID string `json:"predecessor_id,omitempty"`
		// BaseCommit and Services are saved before publishing the generated ref.
		BaseCommit string   `json:"base_commit,omitempty"`
		Services   []string `json:"services,omitempty"`
		// CandidateCommit pins the assembled result before the branch moves.
		CandidateCommit string `json:"candidate_commit,omitempty"`
		// RecheckingService is the carried slice currently undergoing a check.
		RecheckingService string `json:"rechecking_service,omitempty"`
	}

	// buildTargetSetup records the preparation stage reached for the open build.
	// Once a step stops, the saved reason survives a reload.
	buildTargetSetup struct {
		State  string `json:"state"`
		Step   string `json:"step,omitempty"`
		Reason string `json:"reason,omitempty"`
		// CopyOffer records the missing registered copy setup encountered.
		// It reserves no slot and is replaced by CopyHoldID on acceptance.
		CopyOffer setupCopyOffer `json:"copy_offer,omitzero"`
		// CopyHoldID names the project-owned hold that replaced the offer.
		CopyHoldID string `json:"copy_hold_id,omitempty"`
	}

	// buildTargetCause identifies which input led to a new target.
	buildTargetCause string
)

const (
	// workerWaitOwner is the outcome while the person has paused the build.
	workerWaitOwner = "owner"
	// workerWaitTargetSetup is the outcome before Highbay publishes worker copies.
	workerWaitTargetSetup = "target_setup"

	// buildTargetAgreement applies accepted agreement membership.
	buildTargetAgreement buildTargetCause = "agreement"
	// buildTargetDependencies applies accepted module requirements.
	buildTargetDependencies buildTargetCause = "dependencies"
	// buildTargetProjectMoved applies the current checked-out project commit.
	buildTargetProjectMoved buildTargetCause = "project_moved"
	// buildTargetSetAside applies reconciled agreements after setting one aside.
	buildTargetSetAside buildTargetCause = "set_aside"
	// buildTargetCheckAgain starts fresh checks after an earlier merge.
	buildTargetCheckAgain buildTargetCause = "check_again"
	// buildTargetStoryTests keeps a checked candidate and replaces its inadequate suite.
	buildTargetStoryTests buildTargetCause = "story_tests"
)

// newestAcceptedTarget selects the identity to compare against a person's next
// action, including an action accepted while a predecessor is being prepared.
func (build buildFile) newestAcceptedTarget() *buildTarget {
	if count := len(build.PendingTargets); count > 0 {
		return &build.PendingTargets[count-1].buildTarget
	}
	if build.PendingBaseGen != nil && build.PendingBaseGen.Target != nil {
		return build.PendingBaseGen.Target
	}
	if count := len(build.Targets); count > 0 {
		return &build.Targets[count-1].buildTarget
	}
	return nil
}

// currentCandidate returns the commit assembled for the build's newest accepted
// target, or "" until that target is prepared and assembled.
func (build buildFile) currentCandidate() string {
	accepted, count := build.newestAcceptedTarget(), len(build.Targets)
	if count == 0 || build.Targets[count-1].ID != accepted.ID || build.TargetSetup.State != "ready" {
		return ""
	}
	return build.AssembledCommit
}

// savedOpenBuild selects the current build unless the owner dropped that
// exact start. A caller can still observe a landing in the project checkout.
func (state projectBuilds) savedOpenBuild(provenance madeFromRecord) *buildFile {
	if state.Current == nil || buildDropped(provenance, *state.Current) {
		return nil
	}
	return state.Current
}

// queueTarget appends the owner's new target without restarting a failed
// predecessor. Finish Setup explicitly continues the stopped queue.
func (build *buildFile) queueTarget(target buildTargetTransition) bool {
	if build.TargetSetup.State != "stopped" || (build.PendingBaseGen == nil && len(build.PendingTargets) == 0) {
		build.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	}
	build.PendingTargets = append(build.PendingTargets, target)
	return build.canPreparePendingSetup()
}

// canPreparePendingSetup permits the setup worker to take the next saved
// transition only while the owner has not been asked to finish a stopped step.
func (build buildFile) canPreparePendingSetup() bool {
	return build.TargetSetup.State != "stopped" && (build.PendingBaseGen != nil || len(build.PendingTargets) != 0)
}

// saveBuildTargetSetup updates the outcome only while it still names the
// latest accepted target. A concurrent newer target owns its own setup. A
// ready setup that other reads see (savePublished) schedules automatic
// verification, even when the save returns an error because its flush failed.
func (c *ControlPlane) saveBuildTargetSetup(targetID string, setup buildTargetSetup) error {
	c.mu.Lock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found {
		c.mu.Unlock()
		return err
	}
	current := saved.newestAcceptedTarget()
	if current == nil || current.ID != targetID {
		c.mu.Unlock()
		return nil
	}
	saved.TargetSetup = setup
	err = c.cards.saveOpenBuild(saved)
	shouldReconcile := savePublished(err) && setup.State == "ready" &&
		readyForAutoVerification(saved, c.storedEvaluator())
	c.mu.Unlock()
	if shouldReconcile {
		c.scheduleAutoVerification()
	}
	return err
}

// saveBuildTargetPreparingStep records the active preparation sub-step only
// while the target is still the newest accepted target in preparing state.
// Storage load or save failures are recorded on the active preparation span.
func (c *ControlPlane) saveBuildTargetPreparingStep(ctx context.Context, targetID, step string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
		return
	}
	if !found {
		return
	}
	current := saved.newestAcceptedTarget()
	if current == nil || current.ID != targetID || saved.TargetSetup.State != "preparing" || saved.TargetSetup.Step == step {
		return
	}
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: step}
	if err := c.cards.saveOpenBuild(saved); err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
}

// buildTargetResult exposes target membership without its private design ref.
func buildTargetResult(target *buildTarget) *genhighbay.BuildTarget {
	out := &genhighbay.BuildTarget{
		ID: genhighbay.BuildTargetID(target.ID), ProjectCommit: target.ProjectCommit,
		Agreements: make([]*genhighbay.BuildAgreement, 0, len(target.Agreements)),
	}
	if target.ProjectBranch != "" {
		out.ProjectBranch = &target.ProjectBranch
	}
	for _, agreed := range target.Agreements {
		out.Agreements = append(out.Agreements, &genhighbay.BuildAgreement{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
		})
	}
	return out
}

// targetSetupAcceptsWork is the single readiness predicate for worker
// assignments, checks, and build execution. Once refs, working copies, and
// role registrations are published (start_workers or ready), workers may begin
// work even while remaining worker terminals are still launching.
func (build buildFile) targetSetupAcceptsWork() bool {
	if build.newestAcceptedTarget() == nil {
		return true
	}
	return build.TargetSetup.State == "ready" ||
		(build.TargetSetup.State == "preparing" && build.TargetSetup.Step == "start_workers")
}

// workerWaitReason reports why a build cannot serve assignment material or
// accept a worker call. Pausing takes precedence over target preparation.
func (build buildFile) workerWaitReason() string {
	if build.Paused {
		return workerWaitOwner
	}
	if !build.targetSetupAcceptsWork() {
		return workerWaitTargetSetup
	}
	return ""
}

// targetProgress combines the saved target with the team's last observation.
// The project owner can distinguish a paused build from a user-owned process
// whose terminal the server can only observe.
func (build buildFile) targetProgress(
	team WorkspaceTeam, testerOwesWork bool, repairs []AssignmentGeneration,
) *genhighbay.BuildTargetProgress {
	accepted := build.newestAcceptedTarget()
	if accepted == nil {
		return nil
	}
	progress := &genhighbay.BuildTargetProgress{
		Target: buildTargetResult(accepted), Paused: build.Paused,
		Setup:                  &genhighbay.BuildTargetSetup{},
		RunningAttachedWorkers: []*genhighbay.BuildWorker{},
		QueuedServices:         []*genhighbay.QueuedServiceWork{},
		AssignedWorkers:        []*genhighbay.BuildWorker{},
		WorkerBlockers:         []*genhighbay.BuildWorkerBlocker{},
	}
	if count := len(build.Targets); count > 0 && build.Targets[count-1].ID != accepted.ID {
		progress.PreviousTarget = buildTargetResult(&build.Targets[count-1].buildTarget)
	} else if count >= 2 && build.TargetSetup.State == "preparing" && build.Targets[count-1].ID == accepted.ID {
		// Retain previous_target until setup reaches ready so successor target
		// progress keeps its carry_work step steady through start_workers.
		progress.PreviousTarget = buildTargetResult(&build.Targets[count-2].buildTarget)
	} else if commit := build.currentCandidate(); commit != "" {
		progress.AssembledCommit = &commit
		if build.AutoVerifyFailure != nil && build.AutoVerifyFailure.AssembledCommit == build.AssembledCommit {
			progress.AutoVerifyFailure = &genhighbay.AutoVerifyFailure{
				Reason:   build.AutoVerifyFailure.Reason,
				FailedAt: build.AutoVerifyFailure.FailedAt.UTC().Format(time.RFC3339Nano),
			}
		}
	}
	switch build.TargetSetup.State {
	case "preparing":
		progress.Phase = "preparing"
		progress.Setup.Progress = genhighbay.NewBuildSetupStatePreparing(&genhighbay.BuildSetupPreparing{Step: build.TargetSetup.Step})
	case "stopped":
		progress.Phase = "setup_blocked"
		progress.Setup.Progress = genhighbay.NewBuildSetupStateStopped(&genhighbay.BuildSetupStateBranchStopped{
			Step: build.TargetSetup.Step, Reason: build.TargetSetup.Reason,
		})
	case "ready":
		progress.Phase = "implementing"
		progress.Setup.Progress = genhighbay.NewBuildSetupStateReady(&genhighbay.BuildSetupReady{})
	}
	for _, slice := range build.Slices {
		if slice.State != "queued" {
			continue
		}
		reason := "builder_slot"
		if build.TargetSetup.State != "ready" {
			reason = "build_setup"
		}
		progress.QueuedServices = append(progress.QueuedServices, &genhighbay.QueuedServiceWork{
			TargetID: progress.Target.ID, ServiceKey: slice.ServiceKey, Reason: reason,
		})
	}
	// The owner can review the saved evidence while worker activity is paused.
	if build.TargetSetup.State == "ready" {
		for _, saved := range build.CopyReviews {
			review, current := build.copyReview(saved.Slot)
			if !current || review.Resumed || review.Evidence.ID != saved.Evidence.ID {
				continue
			}
			worker := &genhighbay.BuildWorker{Role: "builder", Handle: review.Handle}
			if review.Service != "" {
				worker.ServiceKey = &review.Service
			}
			progress.WorkerBlockers = append(progress.WorkerBlockers, &genhighbay.BuildWorkerBlocker{
				Worker: worker, Blocker: genhighbay.NewBuildWorkerBlockWorkingCopyReview(&review.Evidence),
			})
		}
	}
	if team.Snapshot == nil {
		return progress
	}
	attentionCtx := roleAttentionContext{
		build:             &build,
		buildPaused:       build.Paused,
		targetPreparing:   build.TargetSetup.State == "preparing",
		activeTargetID:    progress.Target.ID,
		restartingWorkers: team.RestartingWorkers,
		testerOwesWork:    testerOwesWork,
	}
	for _, role := range team.Snapshot.Roles {
		if role.Role != "builder" && role.Role != "test_writer" {
			continue
		}
		worker := &genhighbay.BuildWorker{Role: role.Role, Handle: role.Handle, ServiceKey: role.ServiceKey}
		observed := team.ObservedWork[role.Handle]
		assigned := roleHasAssignment(role)
		owed := assigned && workerBelongsToTarget(role, observed, attentionCtx)
		canBlock := assigned && (observed.AssignedTarget == "" || observed.AssignedTarget == progress.Target.ID)
		if role.Role == "builder" {
			// The latest saved slice can pass before terminal observation picks
			// up the change. Only a saved task or a current repair reopens it.
			slot, registered := resolveBuilderSlot(build, role.Handle)
			owed = owed && (registered && activeSliceIndexForSlot(build, slot) >= 0 ||
				slices.ContainsFunc(repairs, func(repair AssignmentGeneration) bool { return repair.Handle == role.Handle }))
			canBlock = owed
		} else {
			owed = owed && testerOwesWork
		}
		if owed {
			progress.AssignedWorkers = append(progress.AssignedWorkers, worker)
			attentionCtx.assignedWorkers = progress.AssignedWorkers
		}
		if build.Paused && role.Availability == "connected" {
			progress.RunningAttachedWorkers = append(progress.RunningAttachedWorkers, worker)
		}
		if review := build.testerCopyReview(); role.Role == "test_writer" &&
			build.TargetSetup.State == "ready" && review != nil && !review.Resumed {
			progress.WorkerBlockers = append(progress.WorkerBlockers, &genhighbay.BuildWorkerBlocker{
				Worker: worker, Blocker: genhighbay.NewBuildWorkerBlockWorkingCopyReview(&review.Evidence),
			})
			continue
		}
		if build.Paused || build.TargetSetup.State != "ready" || !canBlock {
			continue
		}
		if slices.ContainsFunc(progress.WorkerBlockers, func(item *genhighbay.BuildWorkerBlocker) bool {
			return item.Worker.Handle == role.Handle
		}) {
			continue
		}
		blocker, ok := buildWorkerBlocker(role, team, attentionCtx)
		if !ok {
			continue
		}
		progress.WorkerBlockers = append(progress.WorkerBlockers, &genhighbay.BuildWorkerBlocker{
			Worker: worker, Blocker: blocker,
		})
	}
	return progress
}

// validateBuildTargets checks the history and pending list form one ordered
// sequence. Decoding rejects ambiguous membership or predecessor identities.
func validateBuildTargets(build buildFile) error {
	if err := build.TargetSetup.validateCopyReview(); err != nil {
		return err
	}
	if build.newestAcceptedTarget() != nil {
		switch build.TargetSetup.State {
		case "preparing":
			if build.TargetSetup.Reason != "" {
				return errors.New("build setup still holds a failure after restarting")
			}
			switch build.TargetSetup.Step {
			case "prepare_base", "carry_work", "prepare_workers", "start_workers":
			default:
				return errors.New("preparing build setup has an unknown step")
			}
		case "ready":
			if build.TargetSetup.Step != "" || build.TargetSetup.Reason != "" {
				return errors.New("build setup still holds a failure after restarting")
			}
		case "stopped":
			if build.TargetSetup.Reason == "" {
				return errors.New("stopped build setup has no reason")
			}
			switch build.TargetSetup.Step {
			case "prepare_base", "carry_work", "prepare_workers":
			default:
				return errors.New("stopped build setup has an unknown step")
			}
		default:
			return errors.New("a build target has no setup state")
		}
	}
	ids := make(map[string]struct{}, len(build.Targets)+len(build.PendingTargets))
	var predecessor string
	for i, target := range build.Targets {
		if !commitIDPattern.MatchString(target.BaseCommit) {
			return errors.New("a published build target has an invalid base commit")
		}
		if err := validateBuildTargetInputs(target.buildTarget, ids); err != nil {
			return err
		}
		if target.Cause == buildTargetStoryTests {
			if i == 0 || target.UsesExistingSuite {
				return errors.New("a replacement suite must follow the target that used committed tests")
			}
			previous := build.Targets[i-1]
			if !previous.UsesExistingSuite || target.BaseCommit != previous.BaseCommit ||
				target.DesignCommit != previous.DesignCommit || target.ProjectCommit != previous.ProjectCommit ||
				target.ProjectBranch != previous.ProjectBranch || !slices.Equal(target.Agreements, previous.Agreements) {
				return errors.New("a replacement suite must keep the preceding target's agreements and base")
			}
		}
		predecessor = target.ID
	}
	if build.PendingBaseGen != nil && build.PendingBaseGen.Target != nil {
		target := build.PendingBaseGen.Target
		if predecessor == "" || target.Cause != buildTargetDependencies {
			return errors.New("a dependency target does not follow a published build target")
		}
		if err := validateBuildTargetInputs(*target, ids); err != nil {
			return err
		}
		predecessor = target.ID
	}
	for _, target := range build.PendingTargets {
		if target.PredecessorID != predecessor {
			return errors.New("a pending build target does not follow the preceding target")
		}
		if target.Cause == buildTargetStoryTests {
			return errors.New("a replacement suite must use an already published base")
		}
		if err := validateBuildTargetInputs(target.buildTarget, ids); err != nil {
			return err
		}
		if target.BaseCommit != "" && !commitIDPattern.MatchString(target.BaseCommit) ||
			target.BaseCommit == "" && (len(target.Services) != 0 || target.CandidateCommit != "") ||
			target.CandidateCommit != "" && !commitIDPattern.MatchString(target.CandidateCommit) {
			return errors.New("a pending build target records invalid generated inputs")
		}
		predecessor = target.ID
	}
	if offer := build.TargetSetup.CopyOffer; offer.ID != "" {
		if _, found := ids[offer.TargetID]; !found {
			return errors.New("the stopped setup copy review names an unknown build target")
		}
	}
	return nil
}

// validateBuildTargetInputs checks recorded references before a consumer reads
// a design or changes a build branch.
func validateBuildTargetInputs(target buildTarget, ids map[string]struct{}) error {
	if !opIDPattern.MatchString(target.ID) || !commitIDPattern.MatchString(target.DesignCommit) ||
		!commitIDPattern.MatchString(target.ProjectCommit) {
		return errors.New("a build target has an invalid identity or input commit")
	}
	if _, exists := ids[target.ID]; exists {
		return errors.New("a build target repeats an earlier identity")
	}
	ids[target.ID] = struct{}{}
	if len(target.Agreements) == 0 {
		return errors.New("a build target has no agreements")
	}
	if err := validateBuildAgreements(target.Agreements); err != nil {
		return err
	}
	switch target.Cause {
	case buildTargetAgreement, buildTargetDependencies, buildTargetProjectMoved, buildTargetSetAside,
		buildTargetCheckAgain, buildTargetStoryTests:
		return nil
	default:
		return fmt.Errorf("a build target records an unknown cause %q", target.Cause)
	}
}

// validateBuildAgreements rejects missing references and more than one
// agreement per change within a placement.
func validateBuildAgreements(agreements []buildAgreement) error {
	changes := make(map[string]struct{}, len(agreements))
	for _, agreed := range agreements {
		if agreed.ChangeID == "" || !cardFileDigestPattern.MatchString(agreed.RequestRevision) {
			return errors.New("the project build holds an invalid agreement reference")
		}
		if _, exists := changes[agreed.ChangeID]; exists {
			return fmt.Errorf("the agreement placement holds more than one revision of change %q", agreed.ChangeID)
		}
		changes[agreed.ChangeID] = struct{}{}
	}
	return nil
}
