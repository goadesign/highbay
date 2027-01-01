// This file assembles the team's current assignments and build outcomes
// from saved records and the project checkout without marking work read.
package controlplane

import (
	"context"
	"errors"
	"slices"

	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/codes"
)

// assignmentGenerations deliberately uses the store owner's nonmutating read,
// including builds of earlier revisions. It reports which worker roles
// currently have work on the open build and, for each role with work that has
// not read its current assignment, the generation owed: its build (change,
// revision and start) and what the role's assignment shows of the verdicts.
// The builder's adds the accepted commit; the test writer's adds the report
// number and the verdict's time. Every verdict gives the test writer a new
// generation. Acceptance ends the Tester's work and updates the Builder's
// assignment with the tests commit. The Tester still reads the accepted
// outcome. A dropped build whose test writer cycle has not
// concluded, and a newer build that replaced an in-flight unread cycle, owe
// the test writer a generation the same way.
func (c *ControlPlane) assignmentGenerations(ctx context.Context) (TeamAssignments, error) {
	if err := ctx.Err(); err != nil {
		return TeamAssignments{}, err
	}
	var open *heldBuild
	workspace := c.currentWorkspaceDir()
	result := TeamAssignments{
		Unread: make([]AssignmentGeneration, 0, 2),
	}
	var studioWork []AssignmentGeneration
	// Dropped builds no longer appear in work lists, but their exact identity
	// must remain visible to lifecycle cleanup until a later build replaces it.
	c.mu.RLock()
	// Scan rather than all(): one unreadable card must not refuse the
	// assignment inventory for every readable card. The unreadable card's
	// own work is simply absent until its record is repaired; the failure
	// stays on a span, as in team_progress.go.
	allCards, unreadable, loadErr := c.cards.scan()
	if loadErr == nil && len(unreadable) > 0 {
		_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.scan_cards_for_assignments")
		span.RecordError(unreadable[0].err)
		span.SetStatus(codes.Error, "scan Change Cards for assignments")
		span.End()
	}
	var ownerCards []storedChangeCard
	if loadErr == nil {
		for _, rec := range allCards {
			if rec.owner != c.team.Owner {
				continue
			}
			ownerCards = append(ownerCards, rec)
			designWork, err := designUpdateGeneration(rec)
			if err != nil {
				loadErr = err
				break
			}
			if designWork.Generation != "" {
				// Keep design work separate from any build that ends below.
				studioWork = append(studioWork, designWork)
			}
			studioWork, loadErr = appendSkepticFollowupNotices(studioWork, rec.card.ChangeID, rec.skepticFollowupFindings())
			if loadErr != nil {
				break
			}
		}
		// A saved correction wakes the Architect through the same task the
		// startup read gives a new Architect; see architectBriefTask.
		if loadErr == nil {
			var briefs unevaluatedBriefs
			briefs, loadErr = c.cards.readUnevaluatedBriefs(c.team.Owner, allCards, unreadable)
			for _, brief := range briefs.pending {
				if loadErr != nil {
					break
				}
				var correction AssignmentGeneration
				correction, loadErr = briefCorrectionGeneration(brief)
				if correction.Generation != "" {
					studioWork = append(studioWork, correction)
				}
			}
		}
	}
	var saved buildFile
	var found bool
	var buildState projectBuilds
	if loadErr == nil {
		buildState, loadErr = c.cards.loadProjectBuilds()
		if buildState.Current != nil {
			saved, found = *buildState.Current, true
		} else if count := len(buildState.Finished); count > 0 {
			finished := buildState.Finished[count-1]
			result.BuildIdentity = &BuildIdentity{ChangeID: finished.ChangeID, StartedAt: finished.StartedAt}
			result.Merged, result.Dropped = finished.Merge != nil, finished.Merge == nil
		}
	}
	var provenance madeFromRecord
	var hasProvenance bool
	if loadErr == nil && (result.BuildIdentity != nil || found) {
		provenance, hasProvenance, loadErr = c.cards.loadMadeFrom()
	}
	// Capture the review candidates with the same accepted target the build
	// workers use. Landing is observed once after releasing the card lock.
	var reviewQueue skepticReviewQueue
	if loadErr == nil {
		reviewQueue, loadErr = deriveSkepticOwed(ownerCards, func() (*buildFile, error) {
			return buildState.savedOpenBuild(provenance), nil
		})
	}
	if loadErr == nil && found {
		var record storedChangeCard
		var exists bool
		record, exists, loadErr = c.cards.loadWorkflow(saved.ChangeID)
		if loadErr == nil && (!exists || record.owner != c.team.Owner) {
			loadErr = errors.New("open build has no owned change card")
		}
		if loadErr == nil {
			result.BuildIdentity = &BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}
			result.Dropped = hasProvenance && buildDropped(provenance, saved)
			result.Paused = saved.Paused
			result.WorkerWorkBlocked = saved.workerWaitReason() != ""
			checkState, _ := c.testerCheckState(buildState.TesterCheck)
			result.ReportCheckInFlight = !result.Dropped && saved.TestWriter.State == testsReported &&
				checkState != checkOperationUnconfirmed && !saved.testerCopyReviewBlocks() &&
				buildState.copyUpdate(testerCopySlot) == nil
			target := saved.newestAcceptedTarget()
			if target != nil {
				result.Target = buildTargetResult(target)
				result.TargetReady = saved.targetSetupAcceptsWork()
			}
			open = &heldBuild{file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()}
		}
	}
	var builderOutcomes []AssignmentGeneration
	if loadErr == nil {
		prior := lastClosedBuilderBuild(buildState)
		if prior != nil {
			owned, err := c.ownsClosedBuilderBuild(prior, c.team.Owner)
			loadErr = err
			if !owned {
				prior = nil
			}
		}
		if loadErr == nil {
			builderOutcomes, loadErr = c.builderOutcomeGenerations(open, result.Dropped, prior)
		}
	}
	c.mu.RUnlock()
	if loadErr != nil {
		return TeamAssignments{}, loadErr
	}
	testWork, err := c.testWriterWorkAt(ctx, workspace, buildState, provenance, hasProvenance)
	if err != nil {
		return TeamAssignments{}, err
	}
	workerWork := open != nil && !result.Dropped && !result.WorkerWorkBlocked && c.usableBuild(open.file)
	var runs []verifyrun.Run
	var damaged []verifyrun.DamagedRun
	var landed bool
	var landingErr error
	if workerWork || reviewQueue.build != nil {
		runs, damaged, landingErr = c.buildRunsWithDamage(ctx, c.team.Owner, saved)
		if landingErr != nil && workerWork {
			return TeamAssignments{}, landingErr
		}
		if landingErr == nil {
			landingErr = c.requireReadableBuildRuns(ctx, saved, runs, damaged)
			if landingErr == nil {
				taken, err := observedBuildLanding(ctx, c.currentWorkspaceDir(), saved, runs)
				if err != nil && workerWork {
					return TeamAssignments{}, err
				}
				landingErr = err
				landed = taken != nil
			}
		}
	}
	if reviewQueue.build != nil && landingErr == nil {
		c.mu.RLock()
		current, err := c.loadSkepticOpenBuild()
		c.mu.RUnlock()
		landingErr = err
		if landingErr == nil && (current == nil || !sameBuildLandingInputs(*reviewQueue.build, *current)) {
			landingErr = errors.New("the build changed while reading the Skeptic assignment notices")
		}
	}
	if reviewQueue.build != nil && landingErr != nil && !errors.Is(landingErr, errBuildRunsUnreadable) {
		_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_skeptic_notices")
		recordBuildError(span, landingErr, "read the build for Skeptic assignment notices")
		span.End()
	}
	if err := ctx.Err(); err != nil {
		return TeamAssignments{}, err
	}
	if workerWork {
		build := *open
		saved := build.file
		runs = slices.DeleteFunc(runs, func(run verifyrun.Run) bool { return run.Request.ChangeID != saved.ChangeID })
		anyPassed := false
		for _, run := range runs {
			if run.Request.Plan.RequestRevision != saved.RequestRevision || run.Request.AcceptedAt.Before(saved.StartedAt) || !c.verificationInputsCurrent(build.record, saved, true, run.Request) {
				continue
			}
			switch run.State.Kind {
			case verifyrun.StateRunning:
				result.VerificationInFlight = true
			case verifyrun.StateCompleted, verifyrun.StateNotCompleted:
				passed := run.Passed()
				if passed {
					anyPassed = true
				}
				if result.LatestCompletedRunID == "" {
					result.LatestCompletedRunID = run.Request.RunID
					result.LatestRunPassed = passed
				}
			}
		}
		if anyPassed {
			result.LatestRunPassed = true
		}
		var repairUnread []AssignmentGeneration
		var builderWork bool
		if !saved.TestWriterOnly {
			for _, ws := range saved.WorkerSlots {
				if activeSliceIndexForSlot(saved, ws.Slot) >= 0 && buildState.copyUpdate(ws.Slot) == nil {
					builderWork = true
					break
				}
			}
			if failed := c.builderRepairRun(build, runs); failed != nil && !targetLatestUnknown(runs, damaged, saved) {
				design, err := c.buildDesign(saved, build.record)
				if err != nil {
					return TeamAssignments{}, err
				}
				repairUnread, err = studioVerificationRepairUnread(saved, design, *failed)
				if err != nil {
					return TeamAssignments{}, err
				}
				repairUnread = slices.DeleteFunc(repairUnread, func(notice AssignmentGeneration) bool {
					slot, assigned := resolveBuilderSlot(saved, notice.Handle)
					return assigned && buildState.copyUpdate(slot) != nil
				})
				builderWork = builderWork || len(repairUnread) > 0
			}
		}
		if !saved.TestWriterOnly && len(saved.WorkerSlots) > 0 {
			result.WorkerTasks = make(map[string]BuildWork, len(saved.WorkerSlots)+1)
			result.WorkerHasWork = make(map[string]bool, len(saved.WorkerSlots))
			result.WorkerSlices = make(map[string]string, len(saved.WorkerSlots))
			for _, ws := range saved.WorkerSlots {
				if ws.Handle == "" {
					continue
				}
				result.WorkerHasWork[ws.Handle] =
					activeSliceIndexForSlot(saved, ws.Slot) >= 0 && buildState.copyUpdate(ws.Slot) == nil
				if result.WorkerHasWork[ws.Handle] {
					if task := saved.builderWork(ws.Slot); task != nil {
						result.WorkerTasks[ws.Handle] = *task
					}
				}
				if slice := builderDisplaySlice(saved, ws.Slot); slice != nil {
					result.WorkerSlices[ws.Handle] = slice.ServiceKey
				}
			}
			for _, rw := range repairUnread {
				if rw.Handle != "" {
					result.WorkerHasWork[rw.Handle] = true
				}
			}
		}
		if builderWork {
			result.BuilderHasWork = true
			if !saved.TestWriterOnly {
				if len(repairUnread) > 0 {
					for _, repair := range repairUnread {
						if !hasBuilderOutcome(builderOutcomes, repair.Handle) {
							result.addGeneration(repair)
						}
					}
				} else {
					for _, ws := range saved.WorkerSlots {
						if hasBuilderOutcome(builderOutcomes, ws.Handle) || buildState.copyUpdate(ws.Slot) != nil {
							continue
						}
						activeIdx := activeSliceIndexForSlot(saved, ws.Slot)
						if activeIdx >= 0 {
							if review, held := saved.copyReview(ws.Slot); held {
								if review.Resumed {
									result.Unread = append(result.Unread, review.assignmentNotice(saved.ChangeID))
								}
								continue
							}
							sl := saved.Slices[activeIdx]
							owed, gErr := studioSliceNotice(saved, sl, ws.Handle)
							if gErr != nil {
								return TeamAssignments{}, gErr
							}
							result.addGeneration(owed)
						}
					}
				}
			}
		}
		result.TestWriterHasWork = testWork.startup != nil ||
			testWriterHasWork(build) && !saved.testerCopyReviewBlocks() && buildState.copyUpdate(testerCopySlot) == nil
		if result.WorkerTasks == nil {
			result.WorkerTasks = make(map[string]BuildWork, 2)
		}
		if result.TestWriterHasWork {
			result.WorkerTasks["test_writer"] = saved.testWriterWork()
		}
		// A historical pass may be merged after agreement or test inputs change.
		// Merge completion belongs to the build, independently of current work.
		result.Merged = landed
		if result.Merged {
			result.BuilderHasWork = false
			result.TestWriterHasWork = false
			clear(result.WorkerHasWork)
			clear(result.WorkerTasks)
			result.Unread = nil
			result.Opened = nil
		}
	}
	result.Unread = append(result.Unread, builderOutcomes...)
	// The Tester's owning work read decides material readiness after its
	// outcome-only news. A merged build can still owe news, but no checkout.
	notice, err := testWork.notice()
	if err != nil {
		return TeamAssignments{}, err
	}
	if notice.Generation != "" && (!result.Merged || !notice.Owed()) {
		result.addGeneration(notice)
	}
	for _, item := range reviewQueue.work {
		eligibility := item.eligibility(landed, landingErr)
		if eligibility == skepticReviewEnded {
			continue
		}
		generation, err := skepticAssignmentGeneration(item.changeID, item.reviewID)
		if err != nil {
			return TeamAssignments{}, err
		}
		if eligibility == skepticReviewUnresolved {
			result.UnresolvedSkeptic = append(result.UnresolvedSkeptic, generation)
		} else {
			studioWork = append(studioWork, generation)
			result.SkepticHasWork = true
		}
	}
	for _, generation := range studioWork {
		result.addGeneration(generation)
	}
	return result, nil
}
