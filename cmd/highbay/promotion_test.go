// This file tests the staged-release promotion target behind
// the project's stored promotion settings.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// workflowTeamFixture accepts build-role registration without starting agents.
type workflowTeamFixture struct {
	// registered records the actual StartBuild admission of its worker folders.
	registered atomic.Bool
}

// TestLoadPromotionConfig checks that only a complete configuration with
// distinct plain binary names outside the bound workspace starts serve.
func TestLoadPromotionConfig(t *testing.T) {
	valid := `{"release_dir":"/rel","binaries":["orders","orders-worker"]}`
	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{"complete", valid, ""},
		{"missing fields", `{"binaries":[]}`, "is missing release_dir, binaries"},
		{"unknown field", strings.TrimSuffix(valid, "}") + `,"extra":1}`, "unknown field"},
		{"legacy suite_id field", strings.TrimSuffix(valid, "}") + `,"suite_id":"orders"}`, "unknown field"},
		{"trailing data", valid + "{}", "data after the configuration"},
		{"binary with a path", strings.Replace(valid, `"orders-worker"`, `"bin/orders-worker"`, 1), "must not contain /"},
		{"parent directory", strings.Replace(valid, `"orders-worker"`, `".."`, 1), "is not a valid artifact name"},
		{"repeated binary", strings.Replace(valid, `"orders-worker"`, `"orders"`, 1), "is listed twice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			wsDir := filepath.Join(root, "ws")
			require.NoError(t, os.MkdirAll(wsDir, 0o755))
			path := filepath.Join(root, "promotion.json")
			require.NoError(t, os.WriteFile(path, []byte(c.content), 0o600))
			target, err := storedPromotionTarget(t, path)
			if c.wantErr != "" {
				assert.ErrorContains(t, err, c.wantErr)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, target)
		})
	}

	// Relative directories are resolved against baseDir once, at load, and
	// paths inside the workspace are rejected.
	root := t.TempDir()
	baseDir, err := filepath.EvalSymlinks(filepath.Join(root, "ops"))
	if err != nil {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "ops"), 0o755))
		baseDir, err = filepath.EvalSymlinks(filepath.Join(root, "ops"))
		require.NoError(t, err)
	}
	wsDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(baseDir, "promotion.json")
	relative := strings.Replace(valid, `"/rel"`, `"release"`, 1)
	require.NoError(t, os.WriteFile(path, []byte(relative), 0o600))
	target, err := storedPromotionTarget(t, path)
	require.NoError(t, err)
	cfg := target.(*releaseTarget).cfg
	assertOutsideDirectory(t, cfg.ReportDir, wsDir)
	assert.NotEqual(t, filepath.Join(baseDir, "reports"), cfg.ReportDir, "project owns reports")
	assert.Equal(t, filepath.Join(baseDir, "release"), cfg.ReleaseDir)
}

// TestReleaseTargetMeasuresStagedBinaries checks that CurrentArtifacts hashes
// the files in the commit's release directory and fails, naming the binary,
// when one is missing or reached through a link that leaves the directory.
func TestReleaseTargetMeasuresStagedBinaries(t *testing.T) {
	commit := strings.Repeat("c", 40)
	release := t.TempDir()
	target := newReleaseTarget(t, release, t.TempDir())
	publish(t, release, commit, map[string]string{"orders": "api v1", "orders-worker": "worker v1"})

	readArtifacts := func() map[string]string {
		t.Helper()
		artifacts, err := target.CurrentArtifacts(t.Context(), commit)
		require.NoError(t, err)
		return artifacts
	}
	original := map[string]string{"orders": digestOf("api v1"), "orders-worker": digestOf("worker v1")}
	assert.Equal(t, original, readArtifacts())
	publish(t, release, commit, map[string]string{"orders": "api v1", "orders-worker": "worker v2"})
	assert.Equal(t, map[string]string{"orders": digestOf("api v1"), "orders-worker": digestOf("worker v2")}, readArtifacts())
	publish(t, release, commit, map[string]string{"orders": "api v1", "orders-worker": "worker v1"})
	assert.Equal(t, original, readArtifacts())

	assertRecovery := func(err error, where string) {
		t.Helper()
		require.ErrorContains(t, err, where)
		assert.ErrorContains(t, err, publishReleaseBinariesStep)
		assert.NotContains(t, err.Error(), "/")
	}

	absent := strings.Repeat("d", 40)
	_, err := target.CurrentArtifacts(t.Context(), absent)
	assertRecovery(err, "open release directory for commit "+absent)

	missing := strings.Repeat("e", 40)
	publish(t, release, missing, map[string]string{"orders": "api v1"})
	_, err = target.CurrentArtifacts(context.Background(), missing)
	assertRecovery(err, "read release binary orders-worker for commit "+missing)

	escaping := strings.Repeat("f", 40)
	publish(t, release, escaping, map[string]string{"orders": "api v1"})
	outside := filepath.Join(t.TempDir(), "worker")
	require.NoError(t, os.WriteFile(outside, []byte("worker v1"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(release, escaping, "orders-worker")))
	_, err = target.CurrentArtifacts(context.Background(), escaping)
	require.ErrorContains(t, err, "path escapes from parent", "a link out of the release directory is not followed")
	assert.ErrorContains(t, err, publishReleaseBinariesStep)
	assert.NotContains(t, err.Error(), outside)
	assert.NotContains(t, err.Error(), release)

	long := strings.Repeat("a", 64)
	publish(t, release, long, map[string]string{"orders": "api v1", "orders-worker": "worker v1"})
	_, err = target.CurrentArtifacts(context.Background(), long)
	assert.NoError(t, err, "a SHA-256 commit ID names a release directory too")

	for _, bad := range []string{"../" + commit, commit + "/..", strings.Repeat("c", 39), strings.ToUpper(commit)} {
		_, err = target.CurrentArtifacts(context.Background(), bad)
		assert.ErrorContains(t, err, "is not a full commit ID", bad)
	}
}

// TestReleaseTargetLoadsTheNamedReport reads the evaluator's saved report
// from the configured report directory and refuses an unknown digest.
func TestReleaseTargetLoadsTheNamedReport(t *testing.T) {
	binding := verify.Binding{
		CandidateCommit: strings.Repeat("c", 40), RequestRevision: strings.Repeat("d", 64),
		SuiteID: "orders", SuiteCommit: strings.Repeat("e", 40), Environment: "sim",
		Artifacts: map[string]string{"orders": digestOf("api v1")},
	}
	saved := saveReport(t, binding, true)
	target := newReleaseTarget(t, t.TempDir(), filepath.Dir(saved.path))
	report, err := target.LoadReport(t.Context(), saved.digest)
	require.NoError(t, err)
	assert.Equal(t, saved.digest, report.Digest)
	assert.Equal(t, binding, report.Binding)
	assert.True(t, report.Passed)
	_, err = target.LoadReport(t.Context(), strings.Repeat("f", 64))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestReleaseTargetRefusesNonRegularFiles stages a FIFO under a binary's
// name and checks that CurrentArtifacts fails promptly instead of blocking on it.
func TestReleaseTargetRefusesNonRegularFiles(t *testing.T) {
	commit := strings.Repeat("c", 40)
	release := t.TempDir()
	target := newReleaseTarget(t, release, t.TempDir())
	publish(t, release, commit, map[string]string{"orders": "api v1"})
	require.NoError(t, syscall.Mkfifo(filepath.Join(release, commit, "orders-worker"), 0o600))

	done := make(chan error, 1)
	go func() {
		_, err := target.CurrentArtifacts(context.Background(), commit)
		done <- err
	}()
	select {
	case err := <-done:
		assert.ErrorContains(t, err, "orders-worker is not a regular file")
	case <-time.After(10 * time.Second):
		t.Fatal("CurrentArtifacts blocked on a FIFO")
	}
}

// ReadTeam returns this test host's empty team.
func (f *workflowTeamFixture) ReadTeam(context.Context) (*genhighbay.TeamSnapshot, error) {
	return &genhighbay.TeamSnapshot{
		Team:                "test-workflow",
		Channel:             "#test-workflow",
		Roles:               []*genhighbay.TeamRoleState{},
		RecentMessages:      []*genhighbay.TeamMessage{},
		SavedChoices:        map[string]*genhighbay.SavedAgentChoice{},
		DismissedNotices:    []string{},
		ChorusStatus:        "unavailable",
		MaxParallelBuilders: 4,
	}, nil
}

// ReadWorkspaceTeam returns the test host's empty team and no channel requests.
func (f *workflowTeamFixture) ReadWorkspaceTeam(ctx context.Context) (controlplane.WorkspaceTeam, error) {
	snapshot, err := f.ReadTeam(ctx)
	return controlplane.WorkspaceTeam{Snapshot: snapshot}, err
}

// ReadConversation returns this test host's empty conversation.
func (f *workflowTeamFixture) ReadConversation(context.Context) (*genhighbay.TeamConversation, error) {
	return &genhighbay.TeamConversation{
		Team: "test-workflow", Channel: "#test-workflow", ChorusStatus: "unavailable", Messages: []*genhighbay.TeamMessage{},
	}, nil
}

// SendMessage refuses: this fixture has no conversation to post to.
func (f *workflowTeamFixture) SendMessage(
	context.Context, *genhighbay.SendTeamMessagePayload, []controlplane.RequestedAnswer,
) (*genhighbay.TeamMessage, error) {
	return nil, errors.New("the test host has no conversation")
}

// SendVerificationReply refuses because the test host does not post messages.
func (f *workflowTeamFixture) SendVerificationReply(
	context.Context, *genhighbay.SendTeamMessagePayload, controlplane.VerificationReplySourceReader,
) (*genhighbay.TeamMessage, error) {
	return nil, errors.New("the test host has no conversation")
}

// WakeArchitect refuses because the test host has no channel or managed agent.
func (f *workflowTeamFixture) WakeArchitect(
	context.Context, controlplane.ArchitectNotice, *genhighbay.WorkspaceAdoption,
) error {
	return errors.New("the test host runs no agents")
}

// PrepareAgentModels refuses because the test host runs no coding agents.
func (f *workflowTeamFixture) PrepareAgentModels(
	context.Context, map[string]*genhighbay.RoleAgentModel,
) (func() error, error) {
	return nil, errors.New("the test host runs no agents")
}

// SetAgentPermissions refuses because the test host runs no coding agents.
func (f *workflowTeamFixture) SetAgentPermissions(context.Context, string, *genhighbay.RoleAgentModel, bool) error {
	return errors.New("the test host runs no agents")
}

// StartRole refuses because the test host runs no coding agents.
func (f *workflowTeamFixture) StartRole(context.Context, *genhighbay.StartTeamRolePayload) error {
	return errors.New("the test host runs no agents")
}

// SaveParallelBuilderLimit refuses because the test host has no live team.
func (f *workflowTeamFixture) SaveParallelBuilderLimit(context.Context, int) error {
	return errors.New("the test host runs no agents")
}

// RestartRole refuses: this fixture runs no agent.
func (f *workflowTeamFixture) RestartRole(context.Context, string, *genhighbay.RoleAgentChoice) error {
	return errors.New("the test host runs no agents")
}

// RestartBuilderSlice refuses: this fixture runs no agent.
func (f *workflowTeamFixture) RestartBuilderSlice(context.Context, string, *genhighbay.RoleAgentChoice) error {
	return errors.New("the test host runs no agents")
}

// CreateTerminalTicket refuses: this fixture has no terminals.
func (f *workflowTeamFixture) CreateTerminalTicket(
	context.Context, *genhighbay.CreateTerminalTicketPayload,
) (*genhighbay.TerminalTicketResult, error) {
	return nil, errors.New("the test host has no terminals")
}

// AttachTerminal refuses: this fixture has no terminals.
func (f *workflowTeamFixture) AttachTerminal(
	context.Context, *genhighbay.AttachRoleTerminalPayload, genhighbay.AttachRoleTerminalServerStream,
) error {
	return errors.New("the test host has no terminals")
}

// StartAgents reports the actual unavailable host rather than fabricating work.
func (f *workflowTeamFixture) StartAgents(
	context.Context, map[string]*genhighbay.RoleAgentChoice,
) (*genhighbay.ProjectTeam, error) {
	return nil, errors.New("the test host does not launch agents")
}

// StartBuildWorkers refuses because this fixture has no agents to start.
func (f *workflowTeamFixture) StartBuildWorkers(context.Context, genhighbay.BuildTargetID) error {
	return errors.New("the test host does not launch agents")
}

// StartTestRepairWorker refuses because this fixture has no agents to start.
func (f *workflowTeamFixture) StartTestRepairWorker(
	context.Context, string, string, genhighbay.RepairReasonKind,
) error {
	return errors.New("the test host does not launch agents")
}

// RepositoryWorkerNeedsResume reports no observed worker in this fixture.
func (f *workflowTeamFixture) RepositoryWorkerNeedsResume(controlplane.CallerKind, string) bool {
	return false
}

// StopTestRepairWorker completes immediately because the fixture owns no agents.
func (f *workflowTeamFixture) StopTestRepairWorker(context.Context, string) error { return nil }

// StartLegacyCleanupWorker refuses because this fixture has no agents to start.
func (f *workflowTeamFixture) StartLegacyCleanupWorker(context.Context, string, string) error {
	return errors.New("the test host does not launch agents")
}

// StopLegacyCleanupWorker completes immediately because the fixture owns no agents.
func (f *workflowTeamFixture) StopLegacyCleanupWorker(context.Context, string) error { return nil }

// AssignmentNotified reports no delivery on this fixture's unstarted team.
func (f *workflowTeamFixture) AssignmentNotified(controlplane.AssignmentGeneration) bool {
	return false
}

// ListAgentOptions reports that this fixture has no installed clients.
func (f *workflowTeamFixture) ListAgentOptions(context.Context) (*genhighbay.ListTeamAgentOptionsResult, error) {
	return &genhighbay.ListTeamAgentOptionsResult{
		Agents:           []*genhighbay.InstalledAgentOption{},
		SuggestedChoices: map[string]*genhighbay.RoleAgentChoice{},
	}, nil
}

// ListInstalledAgents reports no installed executables or launch choices.
func (f *workflowTeamFixture) ListInstalledAgents(
	context.Context,
) (*genhighbay.ListTeamInstalledAgentsResult, error) {
	return &genhighbay.ListTeamInstalledAgentsResult{
		Agents:           []*genhighbay.InstalledAgentExecutable{},
		SuggestedChoices: map[string]*genhighbay.RoleAgentChoice{},
	}, nil
}

// ListInstalledAgentClients reports no installed client families.
func (f *workflowTeamFixture) ListInstalledAgentClients(context.Context) ([]string, error) {
	return []string{}, nil
}

// DismissNotice completes the test-only team operation without a preference store.
func (f *workflowTeamFixture) DismissNotice(context.Context, string) error { return nil }

// AskPersonQuestion completes the test-only question save without side effects.
func (f *workflowTeamFixture) AskPersonQuestion(
	context.Context, string, string, string, string, *genhighbay.PersonQuestionSubject,
) (*genhighbay.AskPersonResult, error) {
	return &genhighbay.AskPersonResult{Answers: []*genhighbay.PersonQuestionAnswer{}}, nil
}

// WithdrawPersonQuestion completes the test-only withdrawal without side effects.
func (f *workflowTeamFixture) WithdrawPersonQuestion(
	context.Context, string, string, string, string,
) (*genhighbay.WithdrawQuestionResult, error) {
	return &genhighbay.WithdrawQuestionResult{Answers: []*genhighbay.PersonQuestionAnswer{}}, nil
}

// DismissPersonQuestion completes the test-only silent dismissal without side effects.
func (f *workflowTeamFixture) DismissPersonQuestion(context.Context, string) error {
	return nil
}

// PendingPersonAnswers completes the test-only answers peek with none pending.
func (f *workflowTeamFixture) PendingPersonAnswers(
	context.Context, string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	return []*genhighbay.PersonQuestionAnswer{}, nil
}

// TakePersonAnswers completes the test-only answers drain with none pending.
func (f *workflowTeamFixture) TakePersonAnswers(
	context.Context, string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	return []*genhighbay.PersonQuestionAnswer{}, nil
}

// StopWorkers completes immediately because this fixture never starts processes.
func (f *workflowTeamFixture) StopWorkers(context.Context, controlplane.BuildIdentity) error {
	return nil
}

// EnsureSkeptic completes immediately because this fixture never starts processes.
func (f *workflowTeamFixture) EnsureSkeptic(
	ctx context.Context, review func(context.Context, func() error) error,
) error {
	return review(ctx, func() error { return nil })
}

// Close completes immediately because this fixture owns no workers.
func (f *workflowTeamFixture) Close() error { return nil }

// RegisterBuildRoles records admission through the existing public team seam.
func (f *workflowTeamFixture) RegisterBuildRoles(context.Context, controlplane.BuildFolders) error {
	f.registered.Store(true)
	return nil
}

// BindAssignments accepts the control plane's assignment reader before supervision starts.
func (f *workflowTeamFixture) BindAssignments(controlplane.AssignmentReader) {}

// SkepticQueueReadBlocked has no review queue in the promotion fixture.
func (f *workflowTeamFixture) SkepticQueueReadBlocked() {}

// BeginSkepticQueueRead has no review queue in the promotion fixture.
func (f *workflowTeamFixture) BeginSkepticQueueRead() controlplane.SkepticQueueRead {
	return controlplane.SkepticQueueRead{}
}

// RecordRoleActivity ignores activity in the promotion fixture.
func (f *workflowTeamFixture) RecordRoleActivity(
	context.Context, controlplane.Principal, string, string, *controlplane.BuildIdentity,
) func(controlplane.RoleStepEnd, string, string) {
	return nil
}

// RecordRoleProgress stamps the acceptance time and retains no report in the fixture.
func (f *workflowTeamFixture) RecordRoleProgress(
	_, _, _, _ string, report *genhighbay.TeamRoleProgress, _ *controlplane.BuildWork,
) error {
	report.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return nil
}

// Supervise ends with its owning control plane and starts no background worker.
func (f *workflowTeamFixture) Supervise(
	ctx context.Context, _ controlplane.AssignmentReader, _ chan struct{},
) error {
	<-ctx.Done()
	return nil
}

// confirmedAnalysis describes the instant-refund request. The card has no
// open questions and includes one deterministic example at the $50 limit.
func confirmedAnalysis() *genhighbay.CP1Analysis {
	return &genhighbay.CP1Analysis{
		Summary:     "Refunds up to $50 are instant.",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
		Examples: []*genhighbay.CP1AnalysisExample{{
			Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
		PreservedBehaviors: []string{},
	}
}

// newReleaseTarget loads a promotion configuration for the orders binaries
// with the given release and report directories.
func newReleaseTarget(t *testing.T, release, reports string) controlplane.PromotionTarget {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "promotion.json")
	content := `{"release_dir":"` + release + `","binaries":["orders","orders-worker"]}`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	target, err := storedPromotionTarget(t, path)
	require.NoError(t, err)
	target.(*releaseTarget).cfg.ReportDir = reports
	return target
}

// publish writes files into a new directory and renames it to
// <release>/<commit>, the way an operator publishes a release: an earlier
// directory for that commit is first renamed aside, complete, never changed
// in place.
func publish(t *testing.T, release, commit string, files map[string]string) {
	t.Helper()
	staged, err := os.MkdirTemp(release, "staging-")
	require.NoError(t, err)
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(staged, name), []byte(content), 0o700))
	}
	dst := filepath.Join(release, commit)
	if _, err := os.Stat(dst); err == nil {
		retired, err := os.MkdirTemp(release, "retired-")
		require.NoError(t, err)
		require.NoError(t, os.Rename(dst, filepath.Join(retired, commit)))
	}
	require.NoError(t, os.Rename(staged, dst))
}

// digestOf returns the hex SHA-256 digest of content.
func digestOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// storedPromotionTarget exercises named-file management and derives report storage at startup.
func storedPromotionTarget(t *testing.T, path string) (controlplane.PromotionTarget, error) {
	t.Helper()
	isolateServeWorkspace(t)
	if err := runProjectSettings("promotion", []string{"set", path}, io.Discard); err != nil {
		return nil, err
	}
	ws, err := configureServeWorkspace()
	return ws.promotionTarget, err
}
