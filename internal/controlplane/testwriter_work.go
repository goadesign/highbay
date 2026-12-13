// This file derives the test writer's current work outcome: the one read a
// test writer starts from and returns to after reporting. Highbay derives
// the outcome from the project build record and the authenticated session,
// so the result alone says what happened and which call is valid next.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
)

// getTestWriterAssignmentSpan names the material read's inner span. The
// waiting read and this span are both left out of the diagnostics history
// (see traces.go), so a waiting test writer's repeated reads do not push
// real operations out of view.
const getTestWriterAssignmentSpan = "highbay.controlplane.get_test_writer_assignment"

const (
	// waitingFinishTurn waits when the client's launch record names a native
	// wake client; waitingReadAgain waits otherwise.
	waitingFinishTurn = genhighbay.WaitingInstruction("finish_turn")
	waitingReadAgain  = genhighbay.WaitingInstruction("read_again")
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

// testWriterWorkSnapshot is one derived outcome before material is loaded.
// assigned and findings snapshots gain their assignment only at serve time,
// through the material read that joins the working copy.
type testWriterWorkSnapshot struct {
	kind                genhighbay.TestWriterWorkKind
	cycle               testerCycleSnapshot
	replacementChangeID string
	replacementRevision string
	waitingReason       string
}

// fingerprint names the outcome's facts so serving can tell whether the
// build moved while it read material. It is compared only inside one call
// and never leaves the server.
func (s testWriterWorkSnapshot) fingerprint() string {
	c := s.cycle
	return fmt.Sprintf("%s|%s|%s|%d|%d|%t|%t|%d|%d|%s|%s|%s", s.kind, c.changeID, c.revision,
		c.startedAt.UnixNano(), c.report, c.read, c.outcomeRead, c.checkedAt.UnixNano(), c.finishedIndex,
		s.replacementChangeID, s.replacementRevision, s.waitingReason)
}

// waiting reports whether serving this outcome may wait for news: no work
// or material available, or an outcome already read whose next news has
// not landed (a checked report, a verdict it cannot act on, or a drop).
// An outcome not yet served is news and serves at once; the repeats after
// it wait server-side instead of spinning. Reported keys on the cycle's
// read fact (reporting itself served that outcome); dropped and
// could_not_run key on outcomeRead, because reading the assignment
// material earlier does not mean this outcome was ever served.
func (s testWriterWorkSnapshot) waiting() bool {
	switch s.kind {
	case genhighbay.TestWriterWorkKindNoWork, genhighbay.TestWriterWorkKindWaiting:
		return true
	case genhighbay.TestWriterWorkKindReported:
		return s.cycle.read
	case genhighbay.TestWriterWorkKindCouldNotRun, genhighbay.TestWriterWorkKindDropped:
		return s.cycle.outcomeRead
	}
	return false
}

// cycleFromBuild snapshots a build file's test writer cycle.
func cycleFromBuild(saved buildFile) testerCycleSnapshot {
	return testerCycleSnapshot{
		changeID: saved.ChangeID, revision: saved.RequestRevision, startedAt: saved.StartedAt,
		state: saved.TestWriter.State, report: saved.ReportNumber, read: saved.TestWriter.Read,
		outcomeRead: saved.TestWriter.OutcomeRead,
		checkedAt:   saved.TestWriter.CheckedAt, commit: saved.TestWriter.Commit,
		reason: saved.TestWriter.Reason, step: saved.TestWriter.Step, finishedIndex: -1,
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
func (c *ControlPlane) deriveTestWriterWork(principal Principal) (testWriterWorkSnapshot, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return testWriterWorkSnapshot{}, err
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		return testWriterWorkSnapshot{}, err
	}
	owned := func(changeID string) (bool, error) {
		record, found, err := c.cards.load(changeID)
		if err != nil {
			return false, err
		}
		return found && record.owner == principal.ID, nil
	}
	noWork := testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindNoWork}
	finished, hasFinished := lastTesterFinishedCycle(state.Finished)
	if current := state.Current; current != nil {
		mine, err := owned(current.ChangeID)
		if err != nil {
			return testWriterWorkSnapshot{}, err
		}
		if !mine {
			return noWork, nil
		}
		if testerBuildUsesWriter(*current, c.storedEvaluator()) {
			cycle := cycleFromBuild(*current)
			dropped := hasProvenance && buildDropped(provenance, *current)
			if dropped {
				if cycle.concluded() {
					return noWork, nil
				}
				if cycle.state != testsAccepted {
					// The drop is this cycle's current truth until it
					// concludes or a newer build supersedes it; the
					// supervisor owes it one generation either way.
					return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindDropped, cycle: cycle}, nil
				}
				// An accepted but unread cycle keeps its verdict below:
				// the drop is the build's outcome, acceptance is the
				// test writer's, and only the verdict tells it anything.
			}
			switch cycle.state {
			case testsAssigned, testsNeedChanges:
				if cycle.state == testsAssigned && hasFinished && finished.inFlightUnread() {
					return testWriterWorkSnapshot{
						kind: genhighbay.TestWriterWorkKindReplaced, cycle: finished,
						replacementChangeID: current.ChangeID, replacementRevision: current.RequestRevision,
					}, nil
				}
				if reason := current.workerWaitReason(); reason != "" {
					return testWriterWorkSnapshot{
						kind: genhighbay.TestWriterWorkKindWaiting, waitingReason: reason,
					}, nil
				}
				if cycle.state == testsNeedChanges {
					return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindFindings, cycle: cycle}, nil
				}
				return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindAssigned, cycle: cycle}, nil
			case testsReported:
				return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindReported, cycle: cycle}, nil
			case testsAccepted:
				return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindAccepted, cycle: cycle}, nil
			case testsCouldNotRun:
				return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindCouldNotRun, cycle: cycle}, nil
			}
			return noWork, nil
		}
		if hasFinished && finished.inFlightUnread() {
			return testWriterWorkSnapshot{
				kind: genhighbay.TestWriterWorkKindReplaced, cycle: finished,
				replacementChangeID: current.ChangeID, replacementRevision: current.RequestRevision,
			}, nil
		}
		if hasFinished && finished.state == testsAccepted && !finished.read {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindAccepted, cycle: finished}, nil
		}
		// A started current build supersedes a finished cycle's dropped
		// outcome, even when this build has no test writer: dropped
		// describes a build that is not the open one.
		return noWork, nil
	}
	if hasFinished {
		if finished.state == testsAccepted && !finished.read {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindAccepted, cycle: finished}, nil
		}
		if hasProvenance &&
			buildDropped(provenance, buildFile{ChangeID: finished.changeID, StartedAt: finished.startedAt}) &&
			!finished.concluded() {
			return testWriterWorkSnapshot{kind: genhighbay.TestWriterWorkKindDropped, cycle: finished}, nil
		}
	}
	return noWork, nil
}

// waitingInstructionFor derives the waiting instruction from the
// authenticated session's launch record, never from a payload.
func waitingInstructionFor(principal Principal) genhighbay.WaitingInstruction {
	if NativeWakeClient(principal.Client) {
		return waitingFinishTurn
	}
	return waitingReadAgain
}

// GetTestWriterAssignment returns the test writer's current work outcome
// and next valid calls. It waits briefly only while the outcome is a
// waiting one (no work, or a read report awaiting its verdict); every
// other outcome returns at once. Material reads join the working copy and
// mark the assignment read exactly as the former per-change read did.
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
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, recordBuildError(span, err, "derive test writer work")
	}
	span.SetAttributes(attribute.String("highbay.work_state", string(snap.kind)))
	return c.serveTestWriterWork(ctx, principal, snap)
}

// waitForTestWriterWork derives the outcome on the shared bounded poll:
// while it is a waiting one (no work yet, or a report whose verdict this
// handle has not read), the derivation repeats until the verdict lands,
// the bounded wait ends, or the server begins to stop. The caller carries
// no cursor: a restarted session in a waiting state waits once and gets
// the truthful outcome.
func (c *ControlPlane) waitForTestWriterWork(
	ctx context.Context, principal Principal,
) (testWriterWorkSnapshot, error) {
	snap, _, err := waitForOutcome(ctx, c,
		func(context.Context) (testWriterWorkSnapshot, error) {
			return c.deriveTestWriterWork(principal)
		},
		func(snap testWriterWorkSnapshot) bool { return !snap.waiting() })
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
		switch snap.kind {
		case genhighbay.TestWriterWorkKindAssigned, genhighbay.TestWriterWorkKindFindings:
			assignment, err := c.readTestWriterAssignment(ctx, snap.cycle.changeID)
			if err != nil {
				next, deriveErr := c.deriveTestWriterWork(principal)
				if deriveErr == nil && next.fingerprint() != snap.fingerprint() {
					snap = next
					continue
				}
				return nil, err
			}
			return c.testWriterOutcome(principal, snap, assignment), nil
		case genhighbay.TestWriterWorkKindReported, genhighbay.TestWriterWorkKindAccepted,
			genhighbay.TestWriterWorkKindCouldNotRun, genhighbay.TestWriterWorkKindDropped,
			genhighbay.TestWriterWorkKindReplaced:
			// A dropped or could_not_run outcome served for the first time
			// also records that this outcome was served, so its repeats
			// wait (see waiting) even when the material was read earlier.
			terminal := snap.kind == genhighbay.TestWriterWorkKindCouldNotRun ||
				snap.kind == genhighbay.TestWriterWorkKindDropped
			if !snap.cycle.read || (terminal && !snap.cycle.outcomeRead) {
				marked, err := c.markTestWriterCycleRead(snap.cycle, terminal)
				if err != nil {
					return nil, err
				}
				if !marked {
					next, err := c.deriveTestWriterWork(principal)
					if err != nil {
						return nil, err
					}
					snap = next
					continue
				}
			}
			return c.testWriterOutcome(principal, snap, nil), nil
		default:
			return c.testWriterOutcome(principal, snap, nil), nil
		}
	}
	return nil, genhighbay.MakeWorkingCopyBusy(errors.New(
		"Your test work changed while Highbay was reading it; call get_test_writer_assignment again."))
}

// markTestWriterCycleRead records that this session read the cycle's
// outcome; outcome additionally records that a dropped or could_not_run
// outcome was served. It reports false when the cycle's build is no
// longer the saved one, so the caller re-derives instead of marking the
// wrong cycle.
func (c *ControlPlane) markTestWriterCycleRead(cycle testerCycleSnapshot, outcome bool) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cycle.finishedIndex >= 0 {
		state, err := c.cards.loadProjectBuilds()
		if err != nil {
			return false, err
		}
		if cycle.finishedIndex >= len(state.Finished) {
			return false, nil
		}
		build := &state.Finished[cycle.finishedIndex]
		if build.ChangeID != cycle.changeID || !build.StartedAt.Equal(cycle.startedAt) {
			return false, nil
		}
		if build.TestWriterRead && (!outcome || build.TestWriterOutcomeRead) {
			return true, nil
		}
		build.TestWriterRead = true
		if outcome {
			build.TestWriterOutcomeRead = true
		}
		return true, c.cards.saveProjectBuilds(state)
	}
	current, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return false, err
	}
	if !found || current.ChangeID != cycle.changeID || !current.StartedAt.Equal(cycle.startedAt) ||
		current.RequestRevision != cycle.revision {
		return false, nil
	}
	if current.TestWriter.Read && (!outcome || current.TestWriter.OutcomeRead) {
		return true, nil
	}
	current.TestWriter.Read = true
	if outcome {
		current.TestWriter.OutcomeRead = true
	}
	return true, c.cards.saveOpenBuild(current)
}

// testWriterOutcome builds the served result for one snapshot: exactly one
// work variant plus the next calls valid from it. Material is carried only
// inside the assigned and findings variants, by construction.
func (c *ControlPlane) testWriterOutcome(
	principal Principal, snap testWriterWorkSnapshot, assignment *genhighbay.TestWriterAssignment,
) *genhighbay.TestWriterAssignmentOutcome {
	cycle := snap.cycle
	instruction := waitingInstructionFor(principal)
	// A session told to finish its turn is never told to read again: the
	// read would return the same waiting outcome every 30 seconds. Only a
	// read_again session is offered the read, and that read waits.
	readAgain := instruction == waitingReadAgain
	var work genhighbay.TestWriterWork
	var next []genhighbay.TestWriterNextAction
	switch snap.kind {
	case genhighbay.TestWriterWorkKindAssigned:
		work = genhighbay.NewTestWriterWorkAssigned(&genhighbay.TestWriterAssigned{Assignment: assignment})
		next = []genhighbay.TestWriterNextAction{nextReportTestsFinished, nextReportProgress}
	case genhighbay.TestWriterWorkKindFindings:
		work = genhighbay.NewTestWriterWorkFindings(&genhighbay.TestWriterFindings{Assignment: assignment})
		next = []genhighbay.TestWriterNextAction{nextReportTestsFinished, nextReportProgress}
	case genhighbay.TestWriterWorkKindReported:
		work = genhighbay.NewTestWriterWorkReported(&genhighbay.TestWriterReported{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
			WhileWaiting: instruction,
		})
		next = []genhighbay.TestWriterNextAction{nextReportProgress}
		if readAgain {
			next = append([]genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}, next...)
		}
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
			WhileWaiting: instruction,
		})
		next = []genhighbay.TestWriterNextAction{nextReportProgress}
		if readAgain {
			next = append([]genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}, next...)
		}
	case genhighbay.TestWriterWorkKindDropped:
		work = genhighbay.NewTestWriterWorkDropped(&genhighbay.TestWriterDropped{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
			WhileWaiting: instruction,
		})
		next = []genhighbay.TestWriterNextAction{}
		if readAgain {
			next = []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}
		}
	case genhighbay.TestWriterWorkKindReplaced:
		work = genhighbay.NewTestWriterWorkReplaced(&genhighbay.TestWriterReplaced{
			ChangeID: cycle.changeID, RequestRevision: cycle.revision, Report: cycle.report,
			ReplacementChangeID: snap.replacementChangeID, ReplacementRequestRevision: snap.replacementRevision,
		})
		next = []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}
	case genhighbay.TestWriterWorkKindWaiting:
		work = genhighbay.NewTestWriterWorkWaiting(&genhighbay.TestWriterWaiting{Reason: snap.waitingReason})
		next = []genhighbay.TestWriterNextAction{}
	default:
		work = genhighbay.NewTestWriterWorkNoWork(&genhighbay.TestWriterNoWork{
			Reason: "none_yet", WhileWaiting: instruction,
		})
		next = []genhighbay.TestWriterNextAction{}
		if readAgain {
			next = []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}
		}
	}
	return &genhighbay.TestWriterAssignmentOutcome{Work: work, NextActions: next}
}
