// This file derives whether a build's passed commits have reached the user's branch.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// eligibleBuildRuns returns every pass belonging to this particular start, newest first.
// Any runsDir read failure is recorded on an OpenTelemetry span and returned
// without filesystem paths so MCP callers never learn private evaluator directories.
func (c *ControlPlane) eligibleBuildRuns(ctx context.Context, owner string, saved buildFile) ([]verifyrun.Run, error) {
	if c.runsDir == "" {
		return nil, nil
	}
	runs, err := verifyrun.List(c.runsDir, owner, saved.ChangeID)
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_build_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", saved.ChangeID)),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read build verification runs")
		span.End()
		return nil, errors.New("saved verification records could not be read")
	}
	var passed []verifyrun.Run
	for _, run := range runs {
		if run.Request.Plan.RequestRevision != saved.RequestRevision ||
			run.Request.AcceptedAt.Before(saved.StartedAt) ||
			run.State.Kind != verifyrun.StateCompleted ||
			!run.State.Report.Passed {
			continue
		}
		if saved.StudioBuild && !studioRunMatchesBuildIdentity(saved, run.Request) {
			continue
		}
		passed = append(passed, run)
	}
	return passed, nil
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

// dropSafeGuidance reports the two cases where the project may already contain
// the desired work despite not holding the exact passed commits.
func dropSafeGuidance(ctx context.Context, repo, base, project, candidate string) (bool, error) {
	ancestor, err := buildCommitInHistory(ctx, repo, base, project)
	if err != nil || !ancestor {
		return !ancestor, err
	}
	common, found, err := mergeBaseCommit(ctx, repo, candidate, project)
	if err != nil || !found {
		return false, err
	}
	paths, err := runGitRead(ctx, repo, "diff-tree", "-r", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--no-relative", "--no-renames", "--name-only", "-z", common, candidate)
	if err != nil {
		return false, err
	}
	names := strings.Split(strings.TrimSuffix(string(paths), "\x00"), "\x00")
	if len(names) == 1 && names[0] == "" {
		return false, nil
	}
	args := append([]string{"log", "--no-show-signature", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--no-relative", "--no-renames", "--diff-merges=first-parent", "--format=", "--name-only", "-z", common + ".." + project, "--"}, names...)
	changed, err := runGitRead(ctx, repo, args...)
	return len(changed) != 0, err
}
