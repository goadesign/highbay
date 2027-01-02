// This file derives whether a build's passed commits have reached the user's branch.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// unreadableVerificationRecovery is the owner's next step when a decision
// needs readable verification evidence for the target.
const unreadableVerificationRecovery = "The latest verification run couldn't be read. Check again."

// eligibleBuildRuns returns each passing attempt the open build can still approve.
func (c *ControlPlane) eligibleBuildRuns(ctx context.Context, owner string, saved buildFile) ([]verifyrun.Run, error) {
	runs, err := c.readBuildRuns(ctx, owner, saved)
	if err != nil {
		return nil, err
	}
	return eligibleBuildRuns(saved, runs), nil
}

// errBuildRunsUnreadable is the sanitized failure build-history reads
// return when the newest target's latest result is unknown: a damaged
// run naming that target is newer than the target's newest readable run
// (or no readable run of the target remains), the same hold approval
// applies through LatestTargetRequest. Readers of the latest result
// treat unknown as neither passed nor failed: disposition, target
// pause, taking, and start refuse on this error instead of treating
// possibly-passed evidence as unfinished, while the Builder assignment
// read waits for verification to run again. Listings degrade per change
// (see readProjectChanges) instead of failing the whole list on it.
var errBuildRunsUnreadable = errors.New("saved verification records could not be read")

// errBuildRunsUnlisted distinguishes a failed directory read from a listing
// that found an unreadable result. Assignment delivery can still serve saved
// work independent of that result when the listing succeeded.
var errBuildRunsUnlisted = fmt.Errorf("list verification runs: %w", errBuildRunsUnreadable)

// targetLatestUnknown reports whether the build's newest accepted
// target's latest result is unknown in one build listing, with the same
// predicate approval applies per target.
func targetLatestUnknown(runs []verifyrun.Run, damaged []verifyrun.DamagedRun, saved buildFile) bool {
	target := saved.newestAcceptedTarget()
	if target == nil {
		return false
	}
	return verifyrun.TargetLatestUnknown(runs, damaged, target.ID)
}

// buildRunsWithDamage reads one numbered build's history and its damaged
// records without judging the latest result. It records failures on a
// span and omits private evaluator directory paths from errors.
func (c *ControlPlane) buildRunsWithDamage(
	ctx context.Context, owner string, saved buildFile,
) ([]verifyrun.Run, []verifyrun.DamagedRun, error) {
	if c.runsDir == "" {
		return nil, nil, nil
	}
	runs, damaged, err := verifyrun.ListBuild(c.runsDir, owner, saved.Number, saved.StartedAt)
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_build_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", saved.ChangeID)),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read build verification runs")
		span.End()
		return nil, nil, errBuildRunsUnlisted
	}
	return runs, damaged, nil
}

// readBuildRuns reads one numbered build's history, newest first, refusing
// while the newest target's latest result is unknown. Older damaged runs
// are contained: newer readable evidence governs, and the damage is
// recorded on the span without hiding the history.
func (c *ControlPlane) readBuildRuns(ctx context.Context, owner string, saved buildFile) ([]verifyrun.Run, error) {
	runs, damaged, err := c.buildRunsWithDamage(ctx, owner, saved)
	if err != nil {
		return nil, err
	}
	if err := c.requireReadableBuildRuns(ctx, saved, runs, damaged); err != nil {
		return nil, err
	}
	return runs, nil
}

// requireReadableBuildRuns applies the latest-result rule to a history the
// caller already read. Unknown evidence blocks decisions that depend on it.
func (c *ControlPlane) requireReadableBuildRuns(
	ctx context.Context, saved buildFile, runs []verifyrun.Run, damaged []verifyrun.DamagedRun,
) error {
	if targetLatestUnknown(runs, damaged, saved) {
		// The damaged record may hide this target's latest result:
		// refuse here so no caller silently replaces the build, drops
		// it, or derives work from an older result. The cause stays on
		// the span.
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_build_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", saved.ChangeID)),
		)
		target := saved.newestAcceptedTarget()
		for _, d := range damaged {
			if target != nil && d.TargetID == target.ID {
				span.RecordError(d.Err)
				break
			}
		}
		span.SetStatus(codes.Error, "read build verification runs")
		span.End()
		return errBuildRunsUnreadable
	}
	c.recordDamagedRuns(ctx, "highbay.controlplane.read_build_runs", saved.ChangeID, damaged)
	return nil
}

// observedBuildLanding checks whether an eligible passing run has reached the
// current checkout of the workspace directory. The caller supplies readable
// history; it takes no lock.
func observedBuildLanding(
	ctx context.Context, workspace string, build buildFile, history []verifyrun.Run,
) (*verifyrun.Run, error) {
	passed := eligibleBuildRuns(build, history)
	if len(passed) == 0 {
		return nil, nil
	}
	return projectBuildTaken(ctx, workspace, build, passed)
}

// eligibleBuildRuns keeps earlier matching passes eligible even if a later
// attempt failed. It leaves the original history available for the build view.
func eligibleBuildRuns(saved buildFile, runs []verifyrun.Run) []verifyrun.Run {
	newest := saved.newestAcceptedTarget()
	if newest == nil {
		return nil
	}
	var passed []verifyrun.Run
	for _, run := range runs {
		if run.Request.AcceptedAt.Before(saved.StartedAt) || !run.Passed() ||
			!saved.startupMatches(run.Request) {
			continue
		}
		for _, target := range saved.Targets {
			last := target.Agreements[len(target.Agreements)-1]
			if run.Request.StoryContext.TargetID == target.ID &&
				run.Request.ChangeID == last.ChangeID && run.Request.Plan.RequestRevision == last.RequestRevision &&
				len(target.Agreements) <= len(newest.Agreements) &&
				slices.Equal(target.Agreements, newest.Agreements[:len(target.Agreements)]) {
				passed = append(passed, run)
				break
			}
		}
	}
	return passed
}

// sameBuildLandingInputs checks whether a fresh record has the same inputs to
// the landing observation. Publication and startup approval can change which
// passing runs may land while the accepted target ID stays put.
func sameBuildLandingInputs(a, b buildFile) bool {
	if a.Number != b.Number || a.ChangeID != b.ChangeID || !a.StartedAt.Equal(b.StartedAt) ||
		!sameAcceptedTarget(a, b) || (a.MergeAttempt == nil) != (b.MergeAttempt == nil) ||
		!slices.EqualFunc(a.Targets, b.Targets, func(a, b publishedBuildTarget) bool { return a.ID == b.ID }) {
		return false
	}
	x, y := a.startup.Approved, b.startup.Approved
	if x == nil || y == nil {
		return x == nil && y == nil
	}
	return x.TargetID == y.TargetID && x.Setup.ID == y.Setup.ID
}

// passingTargetRun finds the passing run of the currently assembled target.
// Earlier targets may still be approved from their own result.
func passingTargetRun(saved buildFile, passed []verifyrun.Run) *verifyrun.Run {
	newest := saved.newestAcceptedTarget()
	if newest == nil {
		return nil
	}
	for _, run := range passed {
		if run.Request.StoryContext.TargetID == newest.ID && run.Request.Plan.CandidateCommit == saved.AssembledCommit {
			return &run
		}
	}
	return nil
}

// commitTaken accepts ancestry or a commit in the project's history holding all
// files changed by the source since its common ancestor with the project.
func commitTaken(ctx context.Context, repo, source, project string) (bool, error) {
	ancestor, err := buildCommitInHistory(ctx, repo, source, project)
	if err != nil || ancestor {
		return ancestor, err
	}
	base, found, err := mergeBaseCommit(ctx, repo, source, project)
	if err != nil || !found {
		return false, err
	}
	paths, err := runGitRead(ctx, repo, "diff-tree", "-r", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--no-relative", "--no-renames", "--name-only", "-z", base, source)
	if err != nil {
		return false, err
	}
	names := strings.Split(strings.TrimSuffix(string(paths), "\x00"), "\x00")
	if len(names) == 1 && names[0] == "" {
		return false, nil
	}
	history, err := runGitRead(ctx, repo, "rev-list", project, "^"+base)
	if err != nil {
		return false, err
	}
	args := append([]string{"ls-tree", "-r", "-z", "--full-tree", source, "--"}, names...)
	wanted, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return false, err
	}
	for _, commit := range strings.Fields(string(history)) {
		args = append([]string{"ls-tree", "-r", "-z", "--full-tree", commit, "--"}, names...)
		actual, err := runGitRead(ctx, repo, args...)
		if err != nil {
			return false, err
		}
		if bytes.Equal(wanted, actual) {
			return true, nil
		}
	}
	return false, nil
}

// runTaken requires the candidate and, for written tests, the same run's suite.
func runTaken(ctx context.Context, repo, project string, run verifyrun.Run) (bool, error) {
	ok, err := commitTaken(ctx, repo, run.Request.Plan.CandidateCommit, project)
	if err != nil || !ok || run.Request.Plan.Tests != verify.TestsWritten {
		return ok, err
	}
	return commitTaken(ctx, repo, run.Request.Plan.SuiteCommit, project)
}

// buildRunTaken observes independent Git integration. A recorded Highbay
// attempt stays open until the merge owner reconciles its exact result.
func buildRunTaken(
	ctx context.Context, repo, project string, saved buildFile, runs []verifyrun.Run,
) (*verifyrun.Run, error) {
	if saved.MergeAttempt != nil {
		return nil, nil
	}
	for _, run := range runs {
		taken, err := runTaken(ctx, repo, project, run)
		if err != nil {
			return nil, err
		}
		if taken {
			return &run, nil
		}
	}
	return nil, nil
}
