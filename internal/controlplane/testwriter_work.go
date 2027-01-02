// This file derives the test writer's current work outcome: the one read a
// test writer starts from and returns to after reporting. Highbay derives
// the outcome from the project build record and the authenticated session,
// so the result alone says what happened and which call is valid next.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"go.opentelemetry.io/otel/attribute"
)

// getTestWriterAssignmentSpan names the material read's inner span. The
// waiting read and this span are both left out of the diagnostics history
// (see traces.go), so a waiting test writer's repeated reads do not push
// real operations out of view.
const getTestWriterAssignmentSpan = "highbay.controlplane.get_test_writer_assignment"

const (
	// The valid next calls a work outcome can name.
	nextGetTestWriterAssignment = genhighbay.TestWriterNextAction("get_test_writer_assignment")
	nextReportTestsFinished     = genhighbay.TestWriterNextAction("report_tests_finished")
	nextReportProgress          = genhighbay.TestWriterNextAction("report_progress")
)

// testerCycleSnapshot is one test writer cycle's saved facts: the current
// build's cycle, or a finished build's snapshot of it. finishedIndex is the
// cycle's index in Finished, or -1 when the cycle is the current build's.
type testerCycleSnapshot struct {
	changeID      string
	revision      string
	startedAt     time.Time
	state         string
	report        int
	read          bool
	outcomeRead   bool
	checkedAt     time.Time
	commit        string
	reason        string
	step          string
	finishedIndex int
	// copyResumeID identifies the owner's recheck notice until material is read.
	copyResumeID string
	// target is the published target the current build's cycle answers to,
	// so a read prepared for one target is never recorded for the next.
	target testerTarget
	// attempt is the assignment's attempt on target
	// (testWriterAssignment.Attempt). An assignment given again after a
	// failed preparation is a new generation, so Highbay wakes the Tester,
	// and a read that served the earlier attempt is never recorded for it.
	attempt int
}

// inFlightUnread reports whether the cycle had a report in flight that this
// session never read a verdict for: reported, or a verdict it has not read.
func (s testerCycleSnapshot) inFlightUnread() bool {
	return !s.read && s.report > 0 &&
		(s.state == testsReported || s.state == testsNeedChanges || s.state == testsCouldNotRun)
}

// concluded reports whether the cycle finished and this session read that.
func (s testerCycleSnapshot) concluded() bool {
	return s.state == testsAccepted && s.read
}

// work derives the outcome of a current cycle from its saved facts. Only
// outcomes that carry assignment material wait for the working copy.
func (s testerCycleSnapshot) work(waitReason string) testWriterWorkSnapshot {
	var kind genhighbay.TestWriterWorkKind
	switch s.state {
	case testsAssigned, testsNeedChanges, testsReadyToResubmit:
		if waitReason != "" {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: waitReason}
		}
		kind = genhighbay.TestWriterWorkKindAssigned
		if s.state == testsNeedChanges {
			kind = genhighbay.TestWriterWorkKindFindings
		}
	case testsReported:
		kind = genhighbay.TestWriterWorkKindReported
	case testsAccepted:
		kind = genhighbay.TestWriterWorkKindAccepted
	case testsCouldNotRun, testsAwaitingCheckCleanup:
		kind = genhighbay.TestWriterWorkKindCouldNotRun
	default:
		return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindNoWork}
	}
	return testWriterWorkSnapshot{kind: kind, cycle: s}
}

// testWriterWorkSnapshot is one derived outcome before material is loaded.
// assigned and findings snapshots gain their assignment only at serve time,
// through the material read that joins the working copy.
type testWriterWorkSnapshot struct {
	kind                genhighbay.TestWriterWorkKind
	cycle               testerCycleSnapshot
	startup             *genhighbay.ServiceStartupAssignment
	replacementChangeID string
	replacementRevision string
	waitingReason       string
	// answersPending reports that a person answer awaits delivery to this
	// handle. Only the wait derivation sets it; it decides when the wait
	// ends, never what is served, so it stays out of the fingerprint.
	answersPending bool
}

// carriesAssignment reports whether the outcome includes the working copy
// and the agreed material the test writer uses to write or revise tests.
func (s testWriterWorkSnapshot) carriesAssignment() bool {
	return s.kind == genhighbay.TestWriterWorkKindAssigned || s.kind == genhighbay.TestWriterWorkKindFindings
}

// needsOutcomeRead identifies a stopped outcome that this cycle still owes
// the Tester, even if its assignment was read before work stopped.
func (s testWriterWorkSnapshot) needsOutcomeRead() bool {
	return !s.cycle.outcomeRead &&
		(s.kind == genhighbay.TestWriterWorkKindCouldNotRun || s.kind == genhighbay.TestWriterWorkKindDropped)
}

// needsDelivery reports that this result has a cycle still owed to the Tester.
// A waiting result does not acknowledge an assignment or verdict.
func (s testWriterWorkSnapshot) needsDelivery() bool {
	switch s.kind {
	case genhighbay.TestWriterWorkKindAssigned, genhighbay.TestWriterWorkKindFindings,
		genhighbay.TestWriterWorkKindReported, genhighbay.TestWriterWorkKindAccepted,
		genhighbay.TestWriterWorkKindCouldNotRun, genhighbay.TestWriterWorkKindDropped,
		genhighbay.TestWriterWorkKindReplaced:
		return !s.cycle.read || s.needsOutcomeRead()
	default:
		return false
	}
}

// fingerprint names the outcome's facts so serving can tell whether the
// build moved while it read material. It is compared only inside one call
// and never leaves the server.
func (s testWriterWorkSnapshot) fingerprint() string {
	c := s.cycle
	return fmt.Sprintf("%s|%s|%s|%s|%d|%d|%t|%t|%d|%d|%s|%s|%s|%s|%s|%s|%d", s.kind, c.state, c.changeID, c.revision,
		c.startedAt.UnixNano(), c.report, c.read, c.outcomeRead, c.checkedAt.UnixNano(), c.finishedIndex,
		s.replacementChangeID, s.replacementRevision, s.waitingReason, c.copyResumeID, c.target.id, c.target.base, c.attempt)
}

// waiting reports whether serving this outcome may wait for news: no work
// or material available, or an outcome already read whose next news has
// not landed (a checked report, a verdict it cannot act on, or a drop).
// An outcome not yet served is news and serves at once; the repeats after
// it wait server-side instead of spinning. Reported and accepted use the
// cycle's read marker. Dropped and could_not_run use outcomeRead because
// the Tester may have read its assignment before receiving either verdict.
// An assignment remains available until the Tester submits its report,
// including when a stopped check's cleanup releases the copy.
func (s testWriterWorkSnapshot) waiting() bool {
	switch s.kind {
	case genhighbay.TestWriterWorkKindNoWork, genhighbay.TestWriterWorkKindWaiting:
		return true
	case genhighbay.TestWriterWorkKindReported, genhighbay.TestWriterWorkKindAccepted:
		return s.cycle.read
	case genhighbay.TestWriterWorkKindCouldNotRun, genhighbay.TestWriterWorkKindDropped:
		return s.cycle.outcomeRead
	}
	return false
}

// notice identifies an unread outcome or a cycle that still needs the Tester.
// Initial and reissued assignments keep their generation until the Tester
// reports, changing from unread to opened after a material read.
func (s testWriterWorkSnapshot) notice() (AssignmentGeneration, error) {
	if s.startup != nil {
		generation, err := assignmentGeneration(s.startup)
		return AssignmentGeneration{Role: "test_writer", Generation: generation, Delivery: AssignmentUnreadWork}, err
	}
	delivery := AssignmentNoticeOnly
	switch s.kind {
	case genhighbay.TestWriterWorkKindNoWork, genhighbay.TestWriterWorkKindReported,
		genhighbay.TestWriterWorkKindWaiting:
		return AssignmentGeneration{}, nil
	case genhighbay.TestWriterWorkKindDropped, genhighbay.TestWriterWorkKindCouldNotRun:
		if s.cycle.outcomeRead {
			return AssignmentGeneration{}, nil
		}
	case genhighbay.TestWriterWorkKindAssigned, genhighbay.TestWriterWorkKindFindings:
		if s.cycle.copyResumeID != "" {
			return AssignmentGeneration{
				Role: "test_writer", Generation: fmt.Sprintf("copy-review-%s-%d", s.cycle.copyResumeID, s.cycle.attempt),
				Delivery: AssignmentUnreadWork,
			}, nil
		}
		delivery = AssignmentUnreadWork
		if s.cycle.read {
			delivery = AssignmentOpenedWork
		}
	default:
		if s.cycle.read {
			return AssignmentGeneration{}, nil
		}
	}
	cycle := s.cycle
	generation, err := assignmentGeneration(struct {
		Kind                                   genhighbay.TestWriterWorkKind
		Change, Revision                       string
		Started, Checked                       time.Time
		Report                                 int
		ReplacementChange, ReplacementRevision string
		Attempt                                int
	}{
		s.kind, cycle.changeID, cycle.revision, cycle.startedAt, cycle.checkedAt, cycle.report,
		s.replacementChangeID, s.replacementRevision, cycle.attempt,
	})
	if err != nil {
		return AssignmentGeneration{}, err
	}
	return AssignmentGeneration{Role: "test_writer", Generation: generation, Delivery: delivery}, nil
}

// cycleFromBuild snapshots a build file's test writer cycle. A stopped
// check's step comes from tester, the request's reading of the operation;
// the Tester reads it only in a could_not_run outcome.
func cycleFromBuild(saved buildFile, tester testerCheckReading) testerCycleSnapshot {
	var copyResumeID string
	if review := saved.testerCopyReview(); review != nil && review.Resumed {
		copyResumeID = string(review.Evidence.ID)
	}
	step := saved.TestWriter.Step
	if saved.TestWriter.verdictState() == testsCouldNotRun {
		step = tester.next(saved).step
	}
	return testerCycleSnapshot{
		changeID: saved.ChangeID, revision: saved.RequestRevision, startedAt: saved.StartedAt,
		state: saved.TestWriter.State, report: saved.ReportNumber, read: saved.TestWriter.Read,
		outcomeRead: saved.TestWriter.OutcomeRead,
		checkedAt:   saved.TestWriter.CheckedAt, commit: saved.TestWriter.Commit,
		reason: saved.TestWriter.Reason, step: step, finishedIndex: -1,
		copyResumeID: copyResumeID, target: saved.testerTarget(), attempt: saved.TestWriter.Attempt,
	}
}

// lastTesterFinishedCycle returns the newest finished build that carried a
// test writer cycle, if any.
func lastTesterFinishedCycle(finished []finishedBuild) (testerCycleSnapshot, bool) {
	for i := len(finished) - 1; i >= 0; i-- {
		build := finished[i]
		if build.TestWriterState == "" {
			continue
		}
		return testerCycleSnapshot{
			changeID: build.ChangeID, revision: build.TestWriterRevision, startedAt: build.StartedAt,
			state: build.TestWriterState, report: build.TestWriterReport, read: build.TestWriterRead,
			outcomeRead: build.TestWriterOutcomeRead,
			checkedAt:   build.TestWriterCheckedAt, commit: build.TestWriterCommit,
			reason: build.TestWriterReason, step: build.TestWriterStep, finishedIndex: i,
		}, true
	}
	return testerCycleSnapshot{}, false
}

// testerBuildUsesWriter reports whether a build carries a test writer cycle
// at all: its roles assign one and the project does not verify with a stored
// evaluator or an existing suite instead.
func testerBuildUsesWriter(saved buildFile, storedEvaluator bool) bool {
	if storedEvaluator || saved.existingSuiteCommit() != "" {
		return false
	}
	return saved.Roles == buildRolesBuilderAndTestWriter || saved.Roles == buildRolesTestWriterOnly
}

// deriveTestWriterWork computes the caller's current work outcome from the
// saved build record alone. It changes nothing: marking a cycle read and
// loading material happen only when an outcome is served. A build belonging
// to another owner reads as no work, never as that owner's facts.
func (c *ControlPlane) deriveTestWriterWork(
	ctx context.Context, principal Principal,
) (testWriterWorkSnapshot, error) {
	workspace := c.currentWorkspaceDir()
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	var provenance madeFromRecord
	var hasProvenance, owned bool
	if err == nil {
		provenance, hasProvenance, owned, err = c.testWriterWorkInputs(state, principal)
	}
	c.mu.RUnlock()
	if err != nil {
		return testWriterWorkSnapshot{}, err
	}
	if !owned {
		return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindNoWork}, nil
	}
	return c.testWriterWorkAt(ctx, workspace, state, provenance, hasProvenance)
}

// testWriterWorkInputs reads the drop record and checks that the caller may
// see the current build. The caller holds the card lock.
func (c *ControlPlane) testWriterWorkInputs(
	state projectBuilds, principal Principal,
) (provenance madeFromRecord, hasProvenance, owned bool, err error) {
	provenance, hasProvenance, err = c.cards.loadMadeFrom()
	if err != nil || state.Current == nil {
		return provenance, hasProvenance, err == nil, err
	}
	record, found, err := c.cards.loadWorkflow(state.Current.ChangeID)
	return provenance, hasProvenance, found && record.owner == principal.ID, err
}

// testWriterWorkAt first offers service startup when the open target needs a
// proposal. The normal test assignment becomes available once the Tester
// submits it, independently of the owner's review.
func (c *ControlPlane) testWriterWorkAt(
	ctx context.Context, workspace string, state projectBuilds, provenance madeFromRecord, hasProvenance bool,
) (testWriterWorkSnapshot, error) {
	testWork := c.testWriterWork(ctx, state, provenance, hasProvenance)
	build := state.Current
	if build == nil || build.newestAcceptedTarget() == nil ||
		build.workerWaitReason() != "" || hasProvenance && buildDropped(provenance, *build) {
		return testWork, nil
	}
	ready, err := c.verificationReadinessAt(ctx, workspace, *build, build.AssembledCommit, state.Startup)
	if err != nil {
		return testWork, err
	}
	return testWork.withStartup(ready), nil
}

// withStartup selects a startup assignment ahead of test work when the
// accepted target's setup still needs the Tester's proposal.
func (s testWriterWorkSnapshot) withStartup(ready verificationReadiness) testWriterWorkSnapshot {
	if len(ready.inputs.commands) == 0 || ready.approved != nil || ready.pending != nil {
		return s
	}
	return testWriterWorkSnapshot{
		kind: genhighbay.TestWriterWorkKindStartup,
		startup: &genhighbay.ServiceStartupAssignment{
			TargetID: genhighbay.BuildTargetID(ready.inputs.targetID), Repository: ready.inputs.repo,
			SourceCommit: ready.inputs.sourceCommit, ModuleDirectory: path.Clean(ready.inputs.prefix),
			Commands: ready.inputs.commands,
		},
	}
}

// testWriterWork derives the outcome from project build records already read
// for the owner. The read and the notice scan both use it without serving work.
func (c *ControlPlane) testWriterWork(
	ctx context.Context, state projectBuilds, provenance madeFromRecord, hasProvenance bool,
) testWriterWorkSnapshot {
	noWork := testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindNoWork}
	finished, hasFinished := lastTesterFinishedCycle(state.Finished)
	if current := state.Current; current != nil {
		if testerBuildUsesWriter(*current, c.storedEvaluator()) {
			// Only a stopped check's step depends on the operation's folder;
			// the wait check below reads it once when work depends on it.
			tester := c.readTesterStep(ctx, *current, state.TesterCheck)
			cycle := cycleFromBuild(*current, tester)
			dropped := hasProvenance && buildDropped(provenance, *current)
			if dropped {
				if cycle.concluded() {
					return noWork
				}
				if cycle.state != testsAccepted {
					// The drop is this cycle's current truth until it
					// concludes or a newer build supersedes it; the
					// supervisor owes it one generation either way.
					return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindDropped, cycle: cycle}
				}
				// An accepted but unread cycle keeps its verdict below:
				// the drop is the build's outcome, acceptance is the
				// test writer's, and only the verdict tells it anything.
			}
			if cycle.state == testsAssigned && hasFinished && finished.inFlightUnread() {
				return testWriterWorkSnapshot{
					kind: genhighbay.TestWriterWorkKindReplaced, cycle: finished,
					replacementChangeID: current.ChangeID, replacementRevision: current.RequestRevision,
				}
			}
			outcome := cycle.work("")
			if state.copyUpdate(testerCopySlot) == nil && state.TesterCheck != nil && !state.TesterCheck.Confirmed &&
				(outcome.carriesAssignment() || cycle.state == testsReported) {
				tester = c.readTesterCheck(ctx, state.TesterCheck)
			}
			return applyTesterWorkWait(state, outcome, tester)
		}
		if hasFinished && finished.inFlightUnread() {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindReplaced, cycle: finished,
				replacementChangeID: current.ChangeID, replacementRevision: current.RequestRevision,
			}
		}
		if hasFinished && finished.state == testsAccepted && !finished.read {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindAccepted, cycle: finished}
		}
		// A started current build supersedes a finished cycle's dropped
		// outcome, even when this build has no test writer: dropped
		// describes a build that is not the open one.
		return noWork
	}
	if hasFinished {
		if finished.state == testsAccepted && !finished.read {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindAccepted, cycle: finished}
		}
		if hasProvenance &&
			buildDropped(provenance, buildFile{ChangeID: finished.changeID, StartedAt: finished.startedAt}) &&
			!finished.concluded() {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindDropped, cycle: finished}
		}
	}
	return noWork
}

// applyTesterWorkWait turns a derived Tester outcome into waiting when a copy
// update, saved Tester check, pause, setup step, or copy review blocks it.
// Both testWriterWork and testerAbsencePreventsProgress call this single owner
// over the same testerCycleSnapshot.work outcome and already-observed check.
func applyTesterWorkWait(
	state projectBuilds, outcome testWriterWorkSnapshot, tester testerCheckReading,
) testWriterWorkSnapshot {
	if outcome.carriesAssignment() {
		if state.copyUpdate(testerCopySlot) != nil {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: testwriter.ErrCopyAdvanceInterrupted.Error(),
			}
		}
		if reason := tester.copyWaitReason(); reason != "" {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: reason,
			}
		}
		waitReason := state.Current.workerWaitReason()
		if waitReason == "" && state.Current.testerCopyReviewBlocks() {
			waitReason = testerCopyReviewWait
		}
		if waitReason != "" {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: waitReason,
			}
		}
		return outcome
	}
	if outcome.kind == genhighbay.TestWriterWorkKindReported {
		if state.copyUpdate(testerCopySlot) != nil {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: testwriter.ErrCopyAdvanceInterrupted.Error(),
			}
		}
		if tester.status == checkOperationUnconfirmed {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: errTesterCheckHeld.Error(),
			}
		}
	}
	return outcome
}

// testerAbsencePreventsProgress reports whether the open build currently has
// an actionable Tester assignment (an unproposed service startup setup or a
// test assignment whose working copy is available), so a stopped or missing
// Tester blocks build progress.
func (c *ControlPlane) testerAbsencePreventsProgress(
	state projectBuilds, tester testerCheckReading, startup *genhighbay.ServiceStartupStatus,
) bool {
	if startup != nil && startup.Progress.Kind() == genhighbay.ServiceStartupProgressKindPreparing {
		return true
	}
	if state.Current == nil || !testerBuildUsesWriter(*state.Current, c.storedEvaluator()) {
		return false
	}
	outcome := cycleFromBuild(*state.Current, tester).work("")
	return applyTesterWorkWait(state, outcome, tester).carriesAssignment()
}

// GetTestWriterAssignment returns the test writer's current work outcome
// and next valid calls. It waits for new work or a person's answer when
// the current outcome has no action or unread news. Material reads join
// the working copy and mark the assignment read.
func (c *ControlPlane) GetTestWriterAssignment(
	ctx context.Context,
) (*genhighbay.TestWriterAssignmentOutcome, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_test_writer_assignment_work")
	defer span.End()
	snap, err := c.waitForTestWriterWork(ctx, principal)
	if err != nil {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return nil, cancelErr
		}
		return nil, recordBuildError(span, err, "derive test writer work")
	}
	outcome, err := c.serveTestWriterWork(ctx, principal, snap)
	if err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.String("highbay.work_state", string(outcome.Work.Kind())))
	outcome.Answers = c.drainPersonAnswers(ctx, span, principal)
	return outcome, nil
}

// waitForTestWriterWork derives the outcome on the shared bounded poll:
// while the outcome is waiting, the derivation repeats until work changes,
// a person answers, the bounded wait ends, or the server begins to stop.
// A restarted session needs no cursor to receive the saved outcome.
func (c *ControlPlane) waitForTestWriterWork(
	ctx context.Context, principal Principal,
) (testWriterWorkSnapshot, error) {
	snap, _, err := waitForOutcome(ctx, c,
		func(readCtx context.Context) (testWriterWorkSnapshot, error) {
			snap, err := c.deriveTestWriterWork(readCtx, principal)
			if err != nil {
				return snap, err
			}
			pending, err := c.pendingPersonAnswers(readCtx, principal)
			snap.answersPending = pending
			return snap, err
		},
		func(snap testWriterWorkSnapshot) bool { return !snap.waiting() || snap.answersPending })
	return snap, err
}

// serveTestWriterWork returns one outcome, loading material for the
// assigned and findings outcomes and marking every other served cycle
// read. If the build moved while serving, it re-derives and serves the
// current outcome instead of acting on the stale one.
func (c *ControlPlane) serveTestWriterWork(
	ctx context.Context, principal Principal, snap testWriterWorkSnapshot,
) (*genhighbay.TestWriterAssignmentOutcome, error) {
	for attempt := 0; attempt < 3; attempt++ {
		if snap.carriesAssignment() {
			read, err := c.readTestWriterAssignment(ctx, snap.cycle)
			if err != nil {
				if cancelErr := ctx.Err(); cancelErr != nil {
					return nil, cancelErr
				}
				next, deriveErr := c.deriveTestWriterWork(ctx, principal)
				if deriveErr == nil && next.fingerprint() != snap.fingerprint() {
					snap = next
					continue
				}
				return nil, err
			}
			return read.work.outcome(read.assignment), nil
		}
		if snap.needsDelivery() {
			marked, err := c.markTestWriterCycleRead(ctx, snap, principal)
			if err != nil {
				return nil, err
			}
			if !marked {
				next, err := c.deriveTestWriterWork(ctx, principal)
				if err != nil {
					return nil, err
				}
				snap = next
				continue
			}
		} else if err := ctx.Err(); err != nil {
			return nil, err
		}
		return snap.outcome(nil), nil
	}
	return nil, genhighbay.MakeWorkingCopyBusy(errors.New(
		"Your test work changed while Highbay was reading it; call get_test_writer_assignment again."))
}

// finishTestWriterRead records the exact outcome prepared while the server
// still holds admission and the working copy turn. A stale result is refused
// so the serving read can derive the outcome that superseded it.
func (c *ControlPlane) finishTestWriterRead(
	ctx context.Context, principal Principal, work *testWriterWorkSnapshot,
) error {
	if !work.carriesAssignment() && !work.needsDelivery() {
		return ctx.Err()
	}
	marked, err := c.markTestWriterCycleRead(ctx, *work, principal)
	if err != nil {
		return err
	}
	if !marked {
		return genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay changed your test work; call get_test_writer_assignment again.",
		))
	}
	work.cycle.outcomeRead = work.cycle.outcomeRead || work.needsOutcomeRead()
	work.cycle.read = true
	return nil
}

// markTestWriterCycleRead reloads the selected outcome as part of delivering
// it. A dropped or failed outcome is recorded independently of its material.
// When the saved outcome changed, the caller derives the new one.
func (c *ControlPlane) markTestWriterCycleRead(
	ctx context.Context, served testWriterWorkSnapshot, principal Principal,
) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return false, err
	}
	provenance, hasProvenance, owned, err := c.testWriterWorkInputs(state, principal)
	if err != nil || !owned {
		return false, err
	}
	latest := c.testWriterWork(ctx, state, provenance, hasProvenance)
	if served.fingerprint() != latest.fingerprint() {
		return false, nil
	}
	var delivery assignmentDelivery
	outcome := latest.needsOutcomeRead()
	if cycle := latest.cycle; cycle.finishedIndex >= 0 {
		delivery = finishedTesterDelivery{build: &state.Finished[cycle.finishedIndex], outcome: outcome}
	} else {
		delivery = testerDelivery{build: state.Current, material: latest.carriesAssignment(), outcome: outcome}
	}
	_, err = c.commitAssignmentDelivery(ctx, state, delivery)
	return err == nil, err
}

// outcome builds the served result for one snapshot: exactly one
// work variant plus the next calls valid from it. Material is carried only
// inside the assigned and findings variants, by construction.
func (snap testWriterWorkSnapshot) outcome(
	assignment *genhighbay.TestWriterAssignment,
) *genhighbay.TestWriterAssignmentOutcome {
	cycle := snap.cycle
	var work genhighbay.TestWriterWork
	next := []genhighbay.TestWriterNextAction{}
	switch snap.kind {
	case genhighbay.TestWriterWorkKindStartup:
		work = genhighbay.NewTestWriterWorkStartup(snap.startup)
		next = []genhighbay.TestWriterNextAction{"propose_service_startup"}
	case genhighbay.TestWriterWorkKindAssigned:
		work = genhighbay.NewTestWriterWorkAssigned(&genhighbay.TestWriterAssigned{Assignment: assignment})
		next = []genhighbay.TestWriterNextAction{nextReportTestsFinished, nextReportProgress}
	case genhighbay.TestWriterWorkKindFindings:
		work = genhighbay.NewTestWriterWorkFindings(&genhighbay.TestWriterFindings{Assignment: assignment})
		next = []genhighbay.TestWriterNextAction{nextReportTestsFinished, nextReportProgress}
	case genhighbay.TestWriterWorkKindReported:
		work = genhighbay.NewTestWriterWorkReported(&genhighbay.TestWriterReported{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
		})
	case genhighbay.TestWriterWorkKindAccepted:
		work = genhighbay.NewTestWriterWorkAccepted(&genhighbay.TestWriterAccepted{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
			Commit: cycle.commit, CheckedAt: verdictTime(cycle.checkedAt),
		})
		next = []genhighbay.TestWriterNextAction{nextReportProgress}
	case genhighbay.TestWriterWorkKindCouldNotRun:
		work = genhighbay.NewTestWriterWorkCouldNotRun(&genhighbay.TestWriterCouldNotRun{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
			Reason: cycle.reason, Step: cycle.step, CheckedAt: verdictTime(cycle.checkedAt),
		})
	case genhighbay.TestWriterWorkKindDropped:
		work = genhighbay.NewTestWriterWorkDropped(&genhighbay.TestWriterDropped{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
		})
	case genhighbay.TestWriterWorkKindReplaced:
		work = genhighbay.NewTestWriterWorkReplaced(&genhighbay.TestWriterReplaced{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
			ReplacementChangeID: snap.replacementChangeID, ReplacementRequestRevision: snap.replacementRevision,
		})
		next = []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}
	case genhighbay.TestWriterWorkKindWaiting:
		work = genhighbay.NewTestWriterWorkWaiting(&genhighbay.TestWriterWaiting{Reason: snap.waitingReason})
	default:
		work = genhighbay.NewTestWriterWorkNoWork(&genhighbay.TestWriterNoWork{
			Reason: "none_yet",
		})
	}
	return &genhighbay.TestWriterAssignmentOutcome{Work: work, NextActions: next}
}
