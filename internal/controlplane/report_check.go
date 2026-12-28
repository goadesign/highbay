// This file judges the test writer's reports: one worker per project checks
// each reported build's working copy against the Story saved with the build,
// records accepted tests on the tests branch, and saves the verdict, so a
// verdict follows report_tests_finished without another call.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// reportChecker is the one worker per project that judges the test
	// writer's reports. New starts its run on the server's context, and
	// Close ends it before the stores close. run judges every
	// build found reported when it starts, then those each report wakes it
	// for. Each judgment opens the test writer's working copy as a build
	// start does (openReportCopy), runs in the project's working-copy turn
	// and is bounded by limit. Its last step (confirm that the build still
	// answers to the report checked, record accepted tests, save the
	// verdict) holds reportMu, so a report cannot fall between the
	// confirmation and the commit. When ctx ends, the steps that run the
	// author's code end with it and nothing is saved: the build stays
	// reported, and the next
	// run judges it.
	reportChecker struct {
		// cp owns the builds, the turn, reportMu, reportWake and the copy.
		cp *ControlPlane
		// limit bounds one report's judgment; checkLimit outside tests.
		limit time.Duration
		// retry is how long after a failed last step or a failed read the
		// checker wakes to judge or read again; retryAfterFailure outside
		// tests.
		retry time.Duration
		// failures counts, per report, the last steps that failed in a row,
		// which bounds the checker's own retries (maxRetriesAfterFailure).
		// Only the checker's goroutine reads and writes it.
		failures map[reportIdentity]int
		// readFailed records that a card or a build could not be read in the
		// round in progress (run), and readFailures counts the rounds in a
		// row in which one could not, which bounds the retries of reads the
		// same way. Only the checker's goroutine reads and writes them.
		readFailed   bool
		readFailures int
		// now gives each verdict its time.
		now func() time.Time
		// copies holds the pin of the report that waits for its check
		// (report_copy.go).
		copies reportCopySlot
	}

	// reportIdentity names the report a judgment answers: the build (its
	// change, revision and start) and the report's number. A new start
	// changes the start time and a new report the number, so a verdict is
	// saved only while the build still answers to the identity it was
	// checked for. Only the report checker saves a verdict, so a build that
	// answers to the identity is still reported.
	reportIdentity struct {
		// Target is the exact accepted target that owns the report.
		Target string `json:"target"`
		// ChangeID, Revision and StartedAt identify the build.
		ChangeID  string    `json:"change_id"`
		Revision  string    `json:"revision"`
		StartedAt time.Time `json:"started_at"`
		// Report is the build's report number.
		Report int `json:"report"`
	}

	// openCopyError is a failure to open the test writer's working copy.
	openCopyError struct {
		// err is openReportCopy's error.
		err error
	}
)

const (
	// checkLimit bounds one report's whole judgment: writing the required
	// tests, the check with its build (ten minutes) and listing (sixty
	// seconds), and recording. The five minutes over the two inner limits
	// cover generation, dependency downloads and git, so it is reached only
	// when something other than the author's build or listing hangs: a cause
	// the test writer cannot fix.
	checkLimit = 15 * time.Minute

	// retryAfterFailure is how long the checker waits before judging again
	// when its last step failed (the build could not be read to confirm it,
	// or the verdict could not be saved), and before reading again when a
	// card or a build could not be read at all. A build left reported then
	// has no check running, and without a later report nothing else would
	// wake the checker. A minute lets a passing cause, such as a full disk
	// freed by the user, clear without judging in a tight loop. A saved
	// dependency check that keeps the slot waits as long before reading its
	// folder or saving it again after a failure.
	retryAfterFailure = time.Minute
	// maxRetriesAfterFailure bounds those retries, for one report's last
	// step and for reads: the checker retries after each of the first three
	// failures in a row, and after the fourth it stops waking itself, and the
	// build waits, still reported, for the next report or the next server
	// start, both of which judge every reported build. A judgment takes
	// minutes, so three retries cover a passing cause without repeating a
	// lasting one forever.
	maxRetriesAfterFailure = 3

	// recordLockRetries is how many times a judgment repeats Record alone when
	// it fails because of index.lock: Git's own commands hold that lock for
	// milliseconds to seconds, whereas a lock still there after these retries
	// is a stale lock.
	recordLockRetries = 5
	// recordLockRetryPause bounds the wait between Record attempts on
	// index.lock: 500 ms lets a running Git command finish without holding
	// reportMu and the working-copy turn for more than a few seconds across
	// recordLockRetries attempts.
	recordLockRetryPause = 500 * time.Millisecond

	// stepOpenCopy, stepLimit and stepFailure
	// are the user's steps of a check that could not run, one per cause; each
	// fits the design's 512 characters. Every check opens the test writer's
	// working copy again, so a report after the fix retries the open.
	stepOpenCopy = "Fix what the reason names, such as the folder's permissions or free disk space, " +
		"then ask the Tester to report again."
	stepLimit = "Check that git and Go module downloads work in the project folder, " +
		"then ask the Tester to report again."
	stepFailure = "Make sure the project's git repository works (git status in the project folder) " +
		"and the disk has free space, then ask the Tester to report again."
	// stepConfirmTesterCheckStop applies while an operation that is not
	// confirmed keeps its evidence: Highbay refuses every report until the
	// project owner confirms in the paused check notice. Only
	// testerCheckReading.next returns it; no verdict saves it.
	stepConfirmTesterCheckStop = "The project owner must confirm that the earlier test commands stopped."
	// stepConfirmTesterCheckAgain applies while a confirmed operation still
	// holds the Tester's working copy because its cleanup did not finish.
	stepConfirmTesterCheckAgain = "The project owner must confirm again to free the Tester's working copy."
	// stepTesterCheckFinishing applies while Highbay still holds the earlier
	// check's lock, so a confirmation is refused until the check returns it.
	stepTesterCheckFinishing = "Highbay is still finishing the earlier test check."
	// stepAskTesterReportAgain is the step the stopped check's verdict saves,
	// for when no operation holds the Tester's working copy any longer. The
	// owner's confirmation never leaves that state: it moves the verdict to
	// cleanup and then gives the Tester its assignment. So it shows only
	// after something outside Highbay removed the check's evidence. The
	// Tester gets no assignment then, and reports again when asked.
	stepAskTesterReportAgain = "Ask the Tester to report again."
	// stepTesterAskedForReport applies once Highbay gave the Tester its
	// assignment again: after the owner's confirmation, or after the owner
	// released a working copy whose report must be made again. Highbay wakes
	// the Tester for the unread assignment when a Tester session runs; the
	// sentence says only what Highbay changed, not that the Tester read it.
	stepTesterAskedForReport = "Highbay reopened the Tester's work for a new report."
	// stepReportOnMovedBranch is the user's step when the tests branch moved
	// while the report was checked: the copy is unchanged, so the same report
	// is checked again on the branch's new commit.
	stepReportOnMovedBranch = "Ask the Tester to report again. Its working copy is unchanged, " +
		"and Highbay checks it on the tests branch's new commit."
	// stepReportAfterInterruptedCopy is the user's step when the copy's
	// folder could not be opened during the check but is back in its folder.
	stepReportAfterInterruptedCopy = "Keep the Tester's working copy in the .highbay-tests folder of the project, " +
		"then ask the Tester to report again."

	// stepDependencies is what the user does when the test module's
	// dependencies could not be downloaded where Highbay runs for a cause
	// outside the test writer's changes. Highbay withholds the download's
	// output, which may hold proxy settings. No command run elsewhere
	// reproduces the server's download, whose environment
	// designeval.GoEnv builds, so the step names what to check on the
	// machine running Highbay, by setting names only. A check and a build
	// start each end it with their own way to run again.
	stepDependencies = "Make sure Go can download the test module's dependencies on the machine running Highbay. " +
		"Its download keeps only PATH, HOME and Go's module settings, such as GOPROXY and GOPRIVATE, from the " +
		"environment highbay was started with, and not HTTPS_PROXY or the SSH agent, so it can fail where a " +
		"download in your own terminal works: check those settings there, and any .netrc or go env -w entries"

	// dependencyDownloadCommand is the optional local diagnostic a failed
	// preparation's dependency_download repair names, run in the test
	// module's folder to see Go's error. It runs with the caller's own
	// environment, so a download that works there proves nothing about
	// Highbay's, and Go can rewrite that folder's go.mod to fix
	// inconsistencies (it saves no checksums without arguments).
	dependencyDownloadCommand = "GOTOOLCHAIN=local GOWORK=off GOFLAGS= go mod download"

	// stepWriteCopy is what the user does when Highbay could not write the
	// required tests into the test writer's working copy. A check and a
	// build start each end it with their own way to run again.
	stepWriteCopy = "Make sure the test module in the Tester's working copy " +
		"(the .highbay-tests folder of the project) can be written and the disk has free space"

	// replacedEvent is the span event of a judgment whose report a newer
	// report or build replaced before its verdict was saved.
	replacedEvent = "a newer report or build replaced the one checked; nothing saved"
)

// Error returns the failure's text.
func (e *openCopyError) Error() string {
	return e.err.Error()
}

// Unwrap returns openReportCopy's error.
func (e *openCopyError) Unwrap() error {
	return e.err
}

// startReportChecker snapshots any reported builds already on disk at startup
// before launching the background worker, so startup recovery runs deterministically
// and post-startup callers never race with an unscheduled initial directory scan.
// Close ends the worker before the stores close.
func (c *ControlPlane) startReportChecker() {
	c.reports = newReportChecker(c)
	c.mu.Lock()
	c.cards.buildsSaved = c.reports.buildsSaved
	c.mu.Unlock()
	initial := c.reports.reported(c.serverCtx)
	c.reportWorker.Go(func() { c.reports.run(c.serverCtx, initial) })
}

// newReportChecker returns the report checker of cp, judging within
// checkLimit and trying again retryAfterFailure after a failed last step or
// read.
func newReportChecker(cp *ControlPlane) *reportChecker {
	return &reportChecker{
		cp: cp, limit: checkLimit, retry: retryAfterFailure, failures: map[reportIdentity]int{}, now: time.Now,
	}
}

// run judges reported builds until ctx ends, one round after another: first
// every build found reported when it starts, as after a restart, then every
// reported build again each time report_tests_finished or one of the
// checker's own retries wakes it. A report made during a judgment leaves its
// wake waiting, so it is judged after the judgment in progress. A round in
// which a card or a build could not be read may have missed a reported build,
// so the checker wakes itself to read again (retryReads). Once ctx ends no
// judgment starts, even when a wake is waiting too.
func (r *reportChecker) run(ctx context.Context, initial []string) {
	defer r.closeReportCopies()
	first := true
	for ctx.Err() == nil {
		var pending []string
		if first {
			first = false
			pending = initial
		} else {
			r.readFailed = false
			pending = r.reported(ctx)
		}
		for _, changeID := range pending {
			if ctx.Err() != nil {
				return
			}
			r.judge(ctx, changeID)
		}
		r.retryReads(ctx)
		select {
		case <-ctx.Done():
		case <-r.cp.reportWake:
		}
	}
}

// reported returns the changes whose usable builds (usableBuild) are
// reported, in the order the builds started. A project that verifies with its
// stored evaluator uses no test writer, so it has none. A card or build that cannot be read is left
// out and recorded on a span (recordReadFailure), which makes the round read
// again later.
func (r *reportChecker) reported(ctx context.Context) []string {
	if r.cp.storedEvaluator() {
		return nil
	}
	r.cp.mu.RLock()
	defer r.cp.mu.RUnlock()
	state, err := r.cp.cards.loadProjectBuilds()
	if err != nil {
		r.recordReadFailure(ctx, err)
		return nil
	}
	if state.Current == nil || state.copyUpdate(testerCopySlot) != nil {
		return nil
	}
	saved := *state.Current
	if !r.cp.usableBuild(saved) || saved.TestWriter.State != testsReported || saved.testerCopyReviewBlocks() {
		return nil
	}
	provenance, hasProvenance, err := r.cp.cards.loadMadeFrom()
	if err != nil {
		r.recordReadFailure(ctx, err)
		return nil
	}
	if hasProvenance && buildDropped(provenance, saved) {
		return nil
	}
	return []string{saved.ChangeID}
}

// judge judges the report of changeID's build in the working-copy turn.
//
// Phase 1 takes the turn, waiting for it, or returns when ctx ends. Phase 2
// reads the build and keeps the identity of its report; a build that is no
// longer reported is left alone, and one that cannot be read is read again
// later (retryReads). Phase 3 writes the required tests into the
// copy from the build's Story and checks the copy, within limit. Phase 4,
// under reportMu, confirms the build still answers to the identity, records
// accepted tests and saves the verdict, marking it unread for the Tester.
// Ordinary cancellation leaves the report for startup recovery. An
// unconfirmed Go stop saves could_not_run even during shutdown, while a
// newer report or build still takes precedence. Other failures to save or
// record are logged and retried at most maxRetriesAfterFailure times.
func (r *reportChecker) judge(ctx context.Context, changeID string) {
	r.cp.work.begin(reportWork)
	defer r.cp.work.finish(reportWork)
	// Idle shutdown can commit while a pending report waits to begin.
	select {
	case <-r.cp.stopping:
		return
	default:
	}
	shouldVerify := r.judgeReport(ctx, changeID)
	if shouldVerify {
		// Reconcile automatic verification after releasing both reportMu and
		// workingCopyTurn so lock ordering matches target preparation and merge.
		r.cp.reconcileAutoVerification(ctx)
	}
}

// judgeReport runs Phases 1-4 of report judgment while holding workingCopyTurn
// and reportMu, reporting whether the saved build is now ready for automatic
// verification once both locks are released.
func (r *reportChecker) judgeReport(ctx context.Context, changeID string) bool {
	// Phase 1: take the turn. A free turn and an ended ctx may both be ready.
	select {
	case r.cp.workingCopyTurn <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-r.cp.workingCopyTurn }()
	if ctx.Err() != nil {
		return false
	}

	// Phase 2: read the build.
	r.cp.mu.RLock()
	state, err := r.cp.cards.loadProjectBuilds()
	var provenance madeFromRecord
	var hasProvenance bool
	if err == nil && state.Current != nil {
		provenance, hasProvenance, err = r.cp.cards.loadMadeFrom()
	}
	r.cp.mu.RUnlock()
	if err != nil {
		r.recordReadFailure(ctx, err)
		return false
	}
	if state.Current == nil || state.copyUpdate(testerCopySlot) != nil {
		return false
	}
	saved := *state.Current
	if saved.ChangeID != changeID || !r.cp.usableBuild(saved) || saved.TestWriter.State != testsReported ||
		saved.testerCopyReviewBlocks() || hasProvenance && buildDropped(provenance, saved) {
		return false
	}
	id := reportIdentityOf(saved)
	ctx, span := r.cp.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_reported_tests", trace.WithAttributes(
		attribute.String("highbay.change_id", id.ChangeID),
		attribute.String("highbay.request_revision", id.Revision),
		attribute.Int("highbay.report_number", id.Report),
	))
	defer span.End()

	// Phase 3: an earlier check that may still run, or whose stop the owner
	// has not finished confirming, keeps the Tester copy, and the report waits
	// for that confirmation to settle it. Otherwise take the copy the report
	// was made in and, before admitting any Go commands, confirm its branch
	// still holds the build's current base; judgment never moves the copy. A
	// copy no longer at its path, or a report without its copy, is the
	// report's could_not_run verdict.
	if err := r.cp.requireTesterCopyAvailable(); err != nil {
		if !errors.Is(err, errTesterCheckHeld) && ctx.Err() == nil {
			recordJudgeFailure(span, err, "read Tester copy ownership")
			r.retryLater(span, id)
		}
		return false
	}
	pin, origin := r.takeReportCopy(id)
	defer r.returnReportCopy(id, pin)
	deadline := time.Now().Add(r.limit)
	checkCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	branch := testwriter.TestsRole.Branch(saved.Number)
	testsBase := saved.testsBaseCommit()
	var copy buildCopy
	var v testwriter.Verdict
	if origin == reportCopyLost {
		err = errReportCopyLost
	} else {
		err = pin.Check()
	}
	if err == nil {
		err = r.requireReportedTestsBase(checkCtx, saved)
	}
	var operationID string
	var unconfirmed bool
	if err == nil {
		operation, lock, admissionErr := r.cp.startTesterCheck(ctx, id, saved.Number)
		if admissionErr != nil {
			if !errors.Is(admissionErr, errTesterCheckHeld) && ctx.Err() == nil {
				recordJudgeFailure(span, admissionErr, "save tester check admission")
				r.retryLater(span, id)
			}
			return false
		}
		if lock == nil {
			return false
		}
		defer func() {
			if err := releaseCheckLock(lock); err != nil {
				span.RecordError(err)
			}
		}()
		operationID = operation.ID
		span.SetAttributes(attribute.String("highbay.check.op_id", operationID))
		copy, v, err = r.check(checkCtx, pin, branch, testsBase, saved.Stories, saved.DesignDeps)
		unconfirmed = goCommandsMayRun(err)
		if !unconfirmed {
			if cleanupErr := r.cp.cards.clearTesterCheckEvidence(lock); cleanupErr != nil {
				recordJudgeFailure(span, cleanupErr, "save tester check cleanup")
				r.retryLater(span, id)
				return false
			}
		}
	}
	if err == nil && v.Accepted() {
		v.Findings = coverageScenarioFindings(saved.TestWriter.CoverageStatements, v.DeclaredScenarios)
	}
	if ctx.Err() != nil && !unconfirmed {
		span.AddEvent("stopped before a verdict; the build stays reported")
		return false
	}
	var verdict testWriterAssignment
	if unconfirmed {
		// While the operation holds the Tester's working copy, next
		// derives the step from it, so the verdict saves the later one.
		verdict = testWriterAssignment{
			State: testsCouldNotRun, Step: stepAskTesterReportAgain,
			Reason: "Highbay could not confirm that the test check's Go commands stopped, so it kept their files.",
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "confirm test check commands stopped")
	} else {
		verdict = r.verdictOf(v, err, deadline)
	}
	failure := err

	// Phase 4: confirm, record and save.
	r.cp.reportMu.Lock()
	defer r.cp.reportMu.Unlock()
	if verdict.State == testsAccepted {
		checkedTip, tipVerdict, tipErr := r.checkReportedTestsTip(checkCtx, saved, pin)
		if ctx.Err() != nil {
			span.AddEvent("stopped before the tests were recorded; the build stays reported")
			return false
		}
		switch {
		case tipErr != nil:
			failure = tipErr
			verdict = r.couldNotRun(tipErr, deadline, "Highbay could not read the tests branch before recording")
		case !tipVerdict.Accepted():
			verdict = r.verdictOf(tipVerdict, nil, deadline)
		default:
			message := fmt.Sprintf("Add the tests Highbay accepted for change %s, report %d", id.ChangeID, id.Report)
			commit, current, confirmErr, recordErr := r.recordAccepted(checkCtx, id, copy, v, branch, checkedTip, message)
			if confirmErr != nil {
				recordJudgeFailure(span, confirmErr, "confirm build")
				r.retryLater(span, id)
				return false
			}
			switch {
			case ctx.Err() != nil:
				span.AddEvent("stopped before a verdict; the build stays reported")
				return false
			case !current:
				span.AddEvent(replacedEvent)
				return false
			case recordErr != nil:
				failure = recordErr
				var author *testwriter.AuthorError
				if commit != "" {
					// A published commit is a durable fact even if the check's
					// deadline elapsed before its index could be published.
					verdict = testWriterAssignment{State: testsCouldNotRun,
						Reason: boundReason(testwriter.WithoutAbsolutePaths(fmt.Sprintf(
							"Tests were recorded as commit %s, but Highbay could not finish recording: %v", commit, recordErr))),
						Step: stepFailure,
					}
				} else if errors.As(recordErr, &author) {
					verdict = r.verdictOf(testwriter.Verdict{}, recordErr, deadline)
				} else {
					verdict = r.couldNotRun(recordErr, deadline, "Highbay could not record the accepted tests")
				}
			default:
				verdict.Commit = commit
			}
		}
	}
	saved, current, err := r.saveVerdict(id, verdict, operationID, unconfirmed)
	if err != nil {
		recordJudgeFailure(span, err, "save verdict")
		if !current {
			if !unconfirmed {
				r.retryLater(span, id)
			}
			return false
		}
	}
	delete(r.failures, id)
	if !current {
		span.AddEvent(replacedEvent)
		return false
	}
	span.SetAttributes(attribute.String("highbay.tests_state", saved.TestWriter.State))
	if saved.TestWriter.State == testsCouldNotRun && !unconfirmed {
		if failure == nil {
			failure = errors.New(saved.TestWriter.Reason)
		}
		span.RecordError(failure)
		span.SetStatus(codes.Error, "the check could not run")
	}
	return readyForAutoVerification(saved, r.cp.storedEvaluator())
}

// requireReportedTestsBase confirms, before any Go command runs, that the
// reported tests branch holds the build's current base. A branch without it,
// moved back after admission or reported after a check that could not run,
// is a working-copy finding that names the branch and the base: Highbay
// checks no tests and blames none, and reading the finding returns the
// assignment, whose read moves the copy. An error means Git could not answer
// and says nothing about the work.
func (r *reportChecker) requireReportedTestsBase(ctx context.Context, saved buildFile) error {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	r.cp.workspaceMu.RLock()
	workspace := r.cp.activeWorkspaceDir
	r.cp.workspaceMu.RUnlock()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return err
	}
	branch := testwriter.TestsRole.Branch(saved.Number)
	base := saved.testsBaseCommit()
	included, err := buildCommitInHistory(work, repo, base, "refs/heads/"+branch)
	if err != nil || included {
		return err
	}
	return &testwriter.AuthorError{Finding: testwriter.Finding{
		Kind: testwriter.FindingWorkingCopy,
		Message: fmt.Sprintf("Your tests branch %s does not include this build's current base %s, so Highbay did not "+
			"check your tests. Call get_test_writer_assignment, then report again on the assignment it returns.", branch, base),
	}}
}

// check opens pin's working copy and checks it, returning the copy, which
// records an accepted verdict. The check generates the required tests for
// stories once and writes them into the copy too, so a copy missing them gets
// them back at each report. A failure to open the copy is an *openCopyError;
// any other error says nothing about the author's work.
func (r *reportChecker) check(
	ctx context.Context, pin *testwriter.CopyPin, branch, base string, stories []designeval.StorySummary,
	designDeps map[string]string,
) (buildCopy, testwriter.Verdict, error) {
	copy, err := r.cp.openReportCopy(ctx, pin, base, designDeps)
	if err != nil {
		return nil, testwriter.Verdict{}, &openCopyError{err: err}
	}
	v, err := copy.Check(ctx, branch, base, stories)
	return copy, v, err
}

// openReportCopy opens pin's copy of the test writer's work using the suite
// in the target base.
func (c *ControlPlane) openReportCopy(
	ctx context.Context, pin *testwriter.CopyPin, base string, designDeps map[string]string,
) (buildCopy, error) {
	command, workspace, err := c.buildSuiteCommand(ctx, base)
	if err != nil {
		return nil, err
	}
	if c.buildCopyFactory != nil {
		return c.buildCopyFactory(ctx, workspace)
	}
	return c.newWriterBuildCopy(pin.Copy(), command, designDeps)
}

// checkReportedTestsTip checks pin's copy of the tests and its branch tip
// before recording. The caller holds workingCopyTurn; this gate never joins a
// copy, marks a read, or rejects tests at B. Only the caller records accepted
// work.
func (r *reportChecker) checkReportedTestsTip(
	ctx context.Context, saved buildFile, pin *testwriter.CopyPin,
) (string, testwriter.Verdict, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	r.cp.workspaceMu.RLock()
	defer r.cp.workspaceMu.RUnlock()
	workspace := r.cp.activeWorkspaceDir
	copy := pin.Copy()
	facts, err := copy.Facts(work)
	if err != nil {
		return "", testwriter.Verdict{}, err
	}
	branch := testwriter.TestsRole.Branch(saved.Number)
	if facts.Detached || facts.Branch != branch || facts.Operation != "none" {
		refusal := copyOffBranchRefusal(
			testwriter.TestsRole, saved.ChangeID, testwriter.TestsRole.Branch(saved.Number),
			true, facts, "report_tests_finished",
		)
		return "", testwriter.Verdict{Findings: []testwriter.Finding{{
			Kind: testwriter.FindingWorkingCopy, Message: testwriter.WithoutAbsolutePaths(refusal.Message),
		}}}, nil
	}
	// On-branch index.lock is left to Record's existing typed retry. Read the
	// exact ref in the project repository, never the copy's authored .git.
	out, err := runGitRead(work, workspace, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", testwriter.Verdict{}, err
	}
	tip := strings.TrimSpace(string(out))
	check, err := r.cp.checkBuildCommit(work, workspace, saved, tip, branch)
	if err != nil {
		return "", testwriter.Verdict{}, err
	}
	var reasons []string
	if !check.OnBranch {
		reasons = append(reasons, fmt.Sprintf("tests commit %s is not on %s", tip, branch))
	}
	testsBase := saved.testsBaseCommit()
	if !check.FromBase {
		reasons = append(reasons, fmt.Sprintf("tests commit %s does not descend from this build's base %s", tip, testsBase))
	}
	reasons = append(reasons, foreignBuildWorkReasons(check.Foreign)...)
	if len(reasons) > 0 {
		message := fmt.Sprintf("%s. Make %s and your working copy hold neither the other builds' commits nor their changes to the named files. Make your own tests again on %s from base %s, uncommitted (Highbay commits what it accepts), then report again.", strings.Join(reasons, "; "), branch, branch, testsBase)
		return "", testwriter.Verdict{Findings: []testwriter.Finding{{
			Kind: testwriter.FindingWorkingCopy, Message: testwriter.WithoutAbsolutePaths(message),
		}}}, nil
	}
	return tip, testwriter.Verdict{}, nil
}

// answersTo reports whether id's build still answers to id, before accepted
// tests are recorded for it. Callers hold c.mu; the checker also holds
// reportMu through its bounded Record attempt so reports and Drop cannot
// cross publication.
func (r *reportChecker) answersTo(id reportIdentity) (bool, error) {
	saved, found, err := r.cp.cards.loadOpenBuild()
	if err != nil || !found || reportIdentityOf(saved) != id {
		return false, err
	}
	provenance, hasProvenance, err := r.cp.cards.loadMadeFrom()
	if err != nil {
		return false, err
	}
	return !hasProvenance || !buildDropped(provenance, saved), nil
}

// recordAccepted records v on branch with message, repeating Record alone up to
// recordLockRetries times when it fails because of index.lock, waiting at most
// recordLockRetryPause between attempts while checkCtx is live. Any other
// error, or checkCtx ending, stops immediately. Confirmation read failures
// return separately so the existing bounded judgment retry remains unchanged.
func (r *reportChecker) recordAccepted(
	checkCtx context.Context, id reportIdentity, copy buildCopy, v testwriter.Verdict,
	branch, checkedTip, message string,
) (commit string, current bool, confirmErr, recordErr error) {
	pause := min(r.retry, recordLockRetryPause)
	for attempt := 0; ; attempt++ {
		// Drop shares c.mu with publication, but never waits for a whole
		// check or retry sequence. Each attempt uses the same L1-checked tip.
		commit, current, confirmErr, recordErr = func() (string, bool, error, error) {
			r.cp.mu.Lock()
			defer r.cp.mu.Unlock()
			cur, cErr := r.answersTo(id)
			if cErr != nil || !cur {
				return "", cur, cErr, nil
			}
			recCommit, rErr := copy.Record(checkCtx, v, branch, checkedTip, message)
			return recCommit, true, nil, rErr
		}()
		if confirmErr != nil || !current {
			return "", current, confirmErr, nil
		}
		var lockErr *testwriter.IndexLockError
		if commit != "" || recordErr == nil || !errors.As(recordErr, &lockErr) || attempt >= recordLockRetries || checkCtx.Err() != nil {
			return commit, true, nil, recordErr
		}
		timer := time.NewTimer(pause)
		select {
		case <-checkCtx.Done():
			timer.Stop()
			return "", true, nil, checkCtx.Err()
		case <-timer.C:
		}
	}
}

// saveVerdict saves verdict on id's build, with its time, when the build
// still answers to id, and marks it unread for the Tester. It returns the
// saved build when its record becomes readable, including if its directory
// sync later fails. A newer report, a replacement or a drop takes precedence.
// Callers hold reportMu.
func (r *reportChecker) saveVerdict(
	id reportIdentity, verdict testWriterAssignment, operationID string, unconfirmed bool,
) (buildFile, bool, error) {
	r.cp.mu.Lock()
	defer r.cp.mu.Unlock()
	state, err := r.cp.cards.loadProjectBuilds()
	if err != nil || state.Current == nil || reportIdentityOf(*state.Current) != id {
		return buildFile{}, false, err
	}
	saved := *state.Current
	provenance, hasProvenance, err := r.cp.cards.loadMadeFrom()
	if err != nil {
		return buildFile{}, false, err
	}
	if hasProvenance && buildDropped(provenance, saved) {
		return buildFile{}, false, nil
	}
	verdict.CheckedAt = r.now().UTC()
	verdict.CoverageStatements = cloneCoverageStatements(saved.TestWriter.CoverageStatements)
	saved.TestWriter = verdict
	state.Current = &saved
	if !unconfirmed && state.TesterCheck != nil && state.TesterCheck.ID == operationID {
		state.TesterCheck = nil
	}
	err = r.cp.cards.saveProjectBuilds(state)
	if !savePublished(err) {
		return buildFile{}, false, err
	}
	return saved, true, err
}

// retryLater wakes the checker after r.retry, as a report would, so the build
// whose judgment of id was lost is judged again, unless id's last step has
// already failed more than maxRetriesAfterFailure times in a row: then it
// records on span that the build waits for the next report or server start.
func (r *reportChecker) retryLater(span trace.Span, id reportIdentity) {
	r.failures[id]++
	if r.failures[id] > maxRetriesAfterFailure {
		span.AddEvent("the last step failed too often in a row; the build waits for the next report or server start")
		return
	}
	r.wakeLater()
}

// retryReads ends a round of run. When a card or a build could not be read in
// it, a reported build may have been left without its check, so the checker
// wakes itself after r.retry to read again, as after a failed last step, at
// most maxRetriesAfterFailure rounds in a row: after that the builds wait for
// the next report or server start, which is recorded on a span. A round that
// read everything starts the count again.
func (r *reportChecker) retryReads(ctx context.Context) {
	if !r.readFailed {
		r.readFailures = 0
		return
	}
	r.readFailures++
	if r.readFailures > maxRetriesAfterFailure {
		_, span := r.cp.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.retry_reported_tests")
		defer span.End()
		span.AddEvent("reading failed too often in a row; reported builds wait for the next report or server start")
		return
	}
	r.wakeLater()
}

// wakeLater wakes the checker after r.retry, as a report would. A wake already
// waiting stands for it, and one sent after the checker stopped is never read.
func (r *reportChecker) wakeLater() {
	time.AfterFunc(r.retry, func() {
		select {
		case r.cp.reportWake <- struct{}{}:
		default:
		}
	})
}

// recordReadFailure records on its own span that the report checker could not
// read a card or a build, and marks the round in progress as having failed a
// read (retryReads).
func (r *reportChecker) recordReadFailure(ctx context.Context, err error) {
	r.readFailed = true
	_, span := r.cp.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_reported_tests")
	defer span.End()
	recordJudgeFailure(span, err, "read builds")
}

// reportIdentityOf returns the identity of saved's latest report.
func reportIdentityOf(saved buildFile) reportIdentity {
	identity := reportIdentity{
		ChangeID:  saved.ChangeID,
		Revision:  saved.RequestRevision,
		StartedAt: saved.StartedAt,
		Report:    saved.ReportNumber,
	}
	if target := saved.newestAcceptedTarget(); target != nil {
		identity.Target = target.ID
	}
	return identity
}

// verdictOf returns the verdict to save for a judgment that returned v and err
// with the given deadline, without its time. Findings stand whenever the
// author can act on them, even at the deadline. Otherwise a judgment that
// returned at or after its deadline could not run, whatever it returned, so
// the limit is reached exactly at the deadline. Any other error could not
// run either; an accepted copy is accepted, with its commit set when it is
// recorded.
func (r *reportChecker) verdictOf(v testwriter.Verdict, err error, deadline time.Time) testWriterAssignment {
	if reportCopyGone(err) {
		return reportCopyVerdict(err)
	}
	if author := (*testwriter.AuthorError)(nil); errors.As(err, &author) {
		return testWriterAssignment{State: testsNeedChanges, Findings: []string{author.Finding.Message}}
	}
	if err == nil && !v.Accepted() {
		findings := make([]string, len(v.Findings))
		for i, f := range v.Findings {
			findings[i] = f.Message
		}
		return testWriterAssignment{State: testsNeedChanges, Findings: findings}
	}
	if err != nil || !time.Now().Before(deadline) {
		return r.couldNotRun(err, deadline, "Highbay's check could not run")
	}
	return testWriterAssignment{State: testsAccepted}
}

// couldNotRun returns the verdict of a check that could not run because of
// err, or because it reached its limit when the deadline has passed: a
// reason, without absolute paths and at most maxCheckReason characters, and
// the user's step for the cause. failed says what failed, for a cause no
// other case names.
func (r *reportChecker) couldNotRun(err error, deadline time.Time, failed string) testWriterAssignment {
	if reportCopyGone(err) {
		return reportCopyVerdict(err)
	}
	var reason, step string
	var open *openCopyError
	var lockErr *testwriter.IndexLockError
	var moved *testwriter.BranchMovedError
	switch {
	case !time.Now().Before(deadline):
		reason, step = fmt.Sprintf("Checking the tests did not finish within %s, "+
			"though building the test program and listing its tests each have their own shorter limit.", limitWords(r.limit)), stepLimit
	case errors.As(err, &moved):
		reason, step = moved.Error(), stepReportOnMovedBranch
	case errors.Is(err, testwriter.ErrCopyInterrupted):
		reason, step = failed+": "+err.Error(), stepReportAfterInterruptedCopy
	case errors.As(err, &open):
		reason, step = "Highbay could not open the Tester's working copy: "+err.Error(), stepOpenCopy
	case errors.Is(err, testwriter.ErrWriteGenerated):
		reason = "Highbay could not write the required tests into the Tester's working copy or its snapshot: " + err.Error()
		step = stepWriteCopy + ", then ask the Tester to report again."
	case errors.Is(err, testwriter.ErrDependencies):
		reason, step = failed+": "+err.Error(), stepDependencies+", then ask the Tester to report again."
	case errors.As(err, &lockErr):
		reason = failed + ": Git's index is locked."
		step = fmt.Sprintf(
			"A Git command, another tool or Highbay may be changing the Tester's working copy. Wait for "+
				"it to finish, then ask the Tester to report again. If %s stays, find which program "+
				"created it and confirm that its work has ended before you remove the file.",
			lockErr.Path,
		)
	default:
		reason, step = failed+": "+err.Error(), stepFailure
	}
	return testWriterAssignment{State: testsCouldNotRun, Reason: boundReason(testwriter.WithoutAbsolutePaths(reason)), Step: step}
}

// limitWords words a limit for a reason: whole minutes as minutes, as for
// checkLimit, anything else as Go prints a duration.
func limitWords(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", int(d/time.Minute))
	}
	return d.String()
}

// boundReason shortens reason to at most maxCheckReason characters, ending a
// shortened one with an ellipsis.
func boundReason(reason string) string {
	if utf8.RuneCountInString(reason) <= maxCheckReason {
		return reason
	}
	runes := []rune(reason)
	return string(runes[:maxCheckReason-1]) + "…"
}

// recordJudgeFailure records err on span as a failure of the report checker.
func recordJudgeFailure(span trace.Span, err error, status string) {
	span.RecordError(err)
	span.SetStatus(codes.Error, status)
}
