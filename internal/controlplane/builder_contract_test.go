// This file exercises the builder-copy contract at its HTTP and request-policy
// boundaries before later slices activate its new operations.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// refusalContractService supplies declared failures through real generated
// transports without pretending the later build/drop implementation exists.
type refusalContractService struct {
	genhighbay.Service
	refusal error
}

// BeginOperation completes the observer for this transport-only fixture.
func (refusalContractService) BeginOperation(principal Principal) func() {
	return ignoreOperation(principal)
}

// AddToBuild returns the test's named refusal without changing a build.
func (s refusalContractService) AddToBuild(
	context.Context, *genhighbay.AddToBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	return nil, s.refusal
}

// DropBuild returns the test's stale-page refusal without changing a build.
func (s refusalContractService) DropBuild(
	context.Context, *genhighbay.DropBuildPayload,
) (*genhighbay.ChangeBuild, error) {
	return nil, s.refusal
}

// GetBuilderAssignment returns the test's working-copy refusal without marking a read.
func (s refusalContractService) GetBuilderAssignment(
	context.Context,
) (*genhighbay.BuilderAssignmentOutcome, error) {
	return nil, s.refusal
}

// TestBuilderCopyRefusalsRoundTripThroughHTTP preserves typed recovery facts,
// including the exact build identity a stale page must show before Drop.
func TestBuilderCopyRefusalsRoundTripThroughHTTP(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	started := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), card.ChangeID)
	branch, own := "'work'", "highbay/build-2"
	cases := []struct {
		name, operation string
		role            CallerKind
		refusal         error
	}{
		{name: "target_changed", operation: "start", role: CallerUser,
			refusal: &genhighbay.BuildTargetChanged{Name: "target_changed", Message: "Review the new target."}},
		{name: "build_changed", operation: "drop", role: CallerUser},
		{name: "drafted_before_drop", operation: "start", role: CallerUser,
			refusal: genhighbay.MakeDraftedBeforeDrop(errors.New("A build was dropped; refresh the draft."))},
		{name: "design_changed_outside", operation: "start", role: CallerUser,
			refusal: genhighbay.MakeDesignChangedOutside(errors.New("Ask the user to commit, then refresh."))},
		{name: "copy_off_branch", operation: "read", role: CallerBuilder,
			refusal: &genhighbay.CopyOffBranch{
				Name: "copy_off_branch", Message: "Your copy is on 'work'; put your work on highbay/build-2 and read again.",
				Branch: &branch, BuildBranch: &own, Operation: "none",
				Uncommitted: []string{"'service.go'"}, UncommittedCount: 1,
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refusal := tc.refusal
			if refusal == nil {
				refusal = &genhighbay.OpenBuildRefusal{
					Name: tc.name, Message: "The shown build changed; read its facts before dropping it.",
					ChangeID: "chg", Build: started,
				}
			}
			service := refusalContractService{Service: cp, refusal: refusal}
			server := httptest.NewServer(NewHTTPHandler(service,
				func(*http.Request) (Principal, error) {
					return Principal{ID: "alice@example.com", Kind: tc.role}, nil
				}))
			defer server.Close()
			var doer goahttp.Doer = server.Client()
			if tc.role == CallerUser {
				doer = currentPageTestClient{server.Client()}
			}
			client := genclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
				doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
			var err error
			switch tc.operation {
			case "start":
				_, err = client.AddToBuild()(t.Context(), &genhighbay.AddToBuildPayload{
					Agreements: []*genhighbay.BuildAgreement{{ChangeID: "chg", RequestRevision: card.RequestRevision}},
					Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
				})
			case "drop":
				_, err = client.DropBuild()(t.Context(), &genhighbay.DropBuildPayload{
					ChangeID: "chg", StartedAt: started.StartedAt,
				})
			case "read":
				_, err = client.GetBuilderAssignment()(t.Context(), nil)
			}
			require.Error(t, err)
			switch wanted := refusal.(type) {
			case *genhighbay.BuildTargetChanged:
				var actual *genhighbay.BuildTargetChanged
				require.ErrorAs(t, err, &actual)
				assert.Equal(t, wanted, actual)
			case *genhighbay.OpenBuildRefusal:
				var actual *genhighbay.OpenBuildRefusal
				require.ErrorAs(t, err, &actual)
				assert.Equal(t, wanted, actual)
			case *genhighbay.CopyOffBranch:
				var actual *genhighbay.CopyOffBranch
				require.ErrorAs(t, err, &actual)
				assert.Equal(t, wanted, actual)
			case *goa.ServiceError:
				var actual *goa.ServiceError
				require.ErrorAs(t, err, &actual)
				assert.Equal(t, wanted.Name, actual.Name)
				assert.Equal(t, wanted.ID, actual.ID)
				assert.Equal(t, wanted.Field, actual.Field)
				assert.Equal(t, wanted.Message, actual.Message)
				assert.Equal(t, wanted.Timeout, actual.Timeout)
				assert.Equal(t, wanted.Temporary, actual.Temporary)
				assert.Equal(t, wanted.Fault, actual.Fault)
				assert.Nil(t, actual.Unwrap(), "the HTTP error carries no private cause")
			}
		})
	}
}

// TestTypedRequestRefusalsRemainExpected keeps ordinary typed conflicts out
// of failure telemetry while preserving real faults, including joined faults.
func TestTypedRequestRefusalsRemainExpected(t *testing.T) {
	t.Parallel()
	copyRefusal := &genhighbay.CopyOffBranch{Name: "copy_off_branch", Message: "Read again."}
	openRefusal := &genhighbay.OpenBuildRefusal{Name: "build_changed", Message: "Merge or drop."}
	cases := []struct {
		name  string
		err   error
		fault bool
	}{
		{name: "copy refusal", err: copyRefusal},
		{name: "wrapped copy refusal", err: fmt.Errorf("read assignment: %w", copyRefusal)},
		{name: "single joined copy refusal", err: errors.Join(copyRefusal)},
		{name: "open build refusal", err: openRefusal},
		{name: "wrapped open build refusal", err: fmt.Errorf("start build: %w", openRefusal)},
		{name: "stale target refusal", err: buildTargetChanged(nil)},
		{name: "answer changed refusal", err: &genhighbay.AnswerChangeConflict{Name: "answer_changed"}},
		{name: "unreadable saved state", err: &genhighbay.UnreadableSavedState{Name: "saved_state_unreadable"}, fault: true},
		{name: "standard refusal", err: genhighbay.MakeConflict(errors.New("Read again."))},
		{name: "wrapped standard refusal", err: fmt.Errorf("read assignment: %w",
			genhighbay.MakeConflict(errors.New("Read again.")))},
		{name: "joined storage failure", err: errors.Join(copyRefusal, errors.New("storage failed")), fault: true},
		{name: "joined cleanup failure", err: fmt.Errorf("read assignment: %w",
			errors.Join(openRefusal, errors.New("cleanup failed"))), fault: true},
		{name: "joined standard refusal and storage failure", err: errors.Join(
			genhighbay.MakeConflict(errors.New("Read again.")), errors.New("storage failed")), fault: true},
		{name: "unexpected failure", err: errors.New("storage failed"), fault: true},
		{name: "service fault", err: &goa.ServiceError{Name: "fault", Message: "storage failed", Fault: true}, fault: true},
		{name: "joined fault", err: errors.Join(copyRefusal,
			&goa.ServiceError{Name: "fault", Message: "storage failed", Fault: true}), fault: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			defer func() { assert.NoError(t, provider.Shutdown(t.Context())) }()
			endpoint := authorizeOperation("get_builder_assignment",
				func(context.Context, any) (any, error) { return nil, tc.err },
				provider.Tracer("test"), nil, ignoreOperation)
			_, err := endpoint(asCaller("alice@example.com", CallerBuilder), nil)
			assert.ErrorIs(t, err, tc.err)
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			assert.Equal(t, tc.fault, spans[0].Status.Code == codes.Error)
			assert.Equal(t, tc.fault, len(spans[0].Events) > 0)
		})
	}
}

// TestBuilderAssignmentNamesItsCurrentFolder verifies that an actionable read records the assignment and names its working folder.
func TestBuilderAssignmentNamesItsCurrentFolder(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	folder, _, _ := cp.currentWorkspaceTarget()
	copyFolder := filepath.Join(folder, testwriter.BuilderRole.Folder)
	card := buildableChange(t, cp, "chg")
	saved := saveAssignedBuildFixture(t, cp, card)
	makeBuildFixtureBuilderCopy(t, cp)
	read, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	assert.Equal(t, copyFolder, read.WorkingFolder)
	assert.Equal(t, testwriter.SliceBranch(saved.Number, saved.Slices[0].ServiceKey), read.Branch)
	assert.Equal(t, saved.CurrentBaseCommit(), read.BaseCommit)
	assert.Equal(t, saved.Answers, read.Answers)
	assert.Equal(t, saved.Examples, read.Examples)
	assert.Equal(t, saved.PreservedBehaviors, read.PreservedBehaviors)
	assert.True(t, read.Read)
}

// TestBuilderReadDeliversReplacementBeforeJoining compares each worker's
// notice and direct read while the same replacement is paused or preparing.
func TestBuilderReadDeliversReplacementBeforeJoining(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	builder := asCaller("alice@example.com", CallerBuilder)
	tester := asCaller("alice@example.com", CallerTestWriter)
	first := buildableChange(t, cp, "first")
	second := buildableChange(t, cp, "second")
	initial := saveAssignedBuildFixture(t, cp, first)
	makeBuildFixtureBuilderCopy(t, cp)
	old, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)

	replacement := fixtureOpenBuild(t, cp, second, buildRolesBuilderAndTestWriter)
	replacement.Number = initial.Number + 1
	replacement.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_workers"}
	cp.mu.Lock()
	state, readErr := cp.cards.loadProjectBuilds()
	var saveErr error
	if readErr == nil {
		state.Current.TestWriter = testWriterAssignment{State: testsReported}
		state.Current.ReportNumber = 1
		state.finishCurrentBuild(nil)
		state.Current = &replacement
		saveErr = cp.cards.saveProjectBuilds(state)
	}
	cp.mu.Unlock()
	require.NoError(t, readErr)
	require.NoError(t, saveErr)

	for _, tc := range []struct {
		reason string
		paused bool
	}{
		{reason: workerWaitTargetSetup},
		{reason: workerWaitOwner, paused: true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			current := replacement
			if tc.paused {
				current.Paused = true
				current.TargetSetup = buildTargetSetup{State: "ready"}
			}
			frozen := state
			frozen.Current = &current
			cp.mu.Lock()
			saveErr := cp.cards.saveProjectBuilds(frozen)
			cp.mu.Unlock()
			require.NoError(t, saveErr)

			notices, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			require.Len(t, notices.Unread, 2)
			assert.Equal(t, "builder", notices.Unread[0].Role)
			assert.Equal(t, NoticeBuilderBuildEnded, notices.Unread[0].NoticeKind)
			assert.Equal(t, "test_writer", notices.Unread[1].Role)
			assert.False(t, notices.Unread[0].Owed())
			assert.False(t, notices.Unread[1].Owed())
			assert.Empty(t, notices.Opened)
			again, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.Equal(t, notices.Unread, again.Unread, "observing work does not consume either generation")

			replaced, err := cp.GetBuilderAssignment(builder)
			require.NoError(t, err)
			work, ok := replaced.Work.AsReplaced()
			require.True(t, ok, "Builder outcome: %s", replaced.Work.Kind())
			assert.Equal(t, first.ChangeID, work.ChangeID)
			assert.Equal(t, first.RequestRevision, work.RequestRevision)
			assert.Equal(t, second.ChangeID, work.ReplacementChangeID)
			assert.Equal(t, second.RequestRevision, work.ReplacementRequestRevision)
			assert.Equal(t, []genhighbay.BuilderNextAction{"get_builder_assignment"}, replaced.NextActions)
			afterBuilder, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.Equal(t, notices.Unread[1:], afterBuilder.Unread, "the Builder consumes only its own notice")

			testReplacement := testWriterOutcome(t, cp, tester)
			testWork, ok := testReplacement.Work.AsReplaced()
			require.True(t, ok, "Tester outcome: %s", testReplacement.Work.Kind())
			assert.Equal(t, second.ChangeID, testWork.ReplacementChangeID)
			assert.Equal(t, []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}, testReplacement.NextActions)
			consumed, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.Empty(t, consumed.Unread, "reading both notices leaves no material to announce")

			// Compare the next derived outcomes on the frozen build. Bounded
			// polling itself is exercised by the assignment-wait tests.
			waitingState, err := builderStateForTest(cp, builder)
			require.NoError(t, err)
			waiting := builderOutcome(waitingState, nil)
			blocked, ok := waiting.Work.AsWaiting()
			require.True(t, ok, "Builder outcome: %s", waiting.Work.Kind())
			assert.Equal(t, second.ChangeID, blocked.ChangeID)
			assert.Equal(t, second.RequestRevision, blocked.RequestRevision)
			assert.Equal(t, tc.reason, blocked.Reason)
			assert.Empty(t, waiting.NextActions)
			testerPrincipal, ok := PrincipalFromContext(tester)
			require.True(t, ok)
			testWaiting, err := cp.deriveTestWriterWork(t.Context(), testerPrincipal)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.TestWriterWorkKindWaiting, testWaiting.kind)
			assert.Equal(t, tc.reason, testWaiting.waitingReason)
			assert.Equal(t, old.Branch, productionBuildGit(t, old.WorkingFolder, "symbolic-ref", "--short", "HEAD"),
				"reading the outcomes leaves the previous working copy in place")
		})
	}

	ready := mustOpenBuildFile(t, cp)
	assert.False(t, ready.Builder.Read)
	ready.Paused = false
	ready.TargetSetup = buildTargetSetup{State: "ready"}
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(ready)
	cp.mu.Unlock()
	require.NoError(t, err)

	current, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, second.ChangeID, current.ChangeID)
	assert.Equal(t, testwriter.SliceBranch(replacement.Number, replacement.Slices[0].ServiceKey), current.Branch)
	assert.True(t, current.Read)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, testWriterOutcome(t, cp, tester).Work.Kind())
}

// TestBuilderCopyOperationsKeepTheirRoles proves that Drop reports no open
// build while only the guide may update the real draft through HTTP.
func TestBuilderCopyOperationsKeepTheirRoles(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	buildableChange(t, cp, "chg")
	server := roleServer(t, cp)
	for _, role := range []string{"user", "guide", "builder", "tests"} {
		t.Run(role, func(t *testing.T) {
			listed := listToolNames(t, server.URL, role)
			assert.False(t, listed["drop_build"])
			assert.Equal(t, role == "guide", listed["update_draft"])
			for _, op := range []struct{ path, body, caller string }{
				{path: "/changes/chg/build/drop", body: `{"started_at":"2026-01-02T03:04:05Z"}`, caller: "user"},
				{path: "/workspace/draft/update", caller: "guide"},
			} {
				status, body := httpCall(t, server.URL, role, http.MethodPost, op.path, op.body)
				if role == op.caller && op.caller == "user" {
					assert.Equal(t, http.StatusNotFound, status, body)
					assert.Contains(t, body, "no open build")
				} else if role == op.caller {
					assert.Equal(t, http.StatusOK, status, body)
					assert.Contains(t, body, "draft_folder")
				} else {
					assert.Equal(t, http.StatusForbidden, status, body)
				}
			}
			assertNoBuildSaved(t, cp, "chg")
		})
	}
}

// TestBuilderAssignmentChecksOwnershipBeforeFolderFacts moves a nested module
// outside its copy so unauthorized calls must refuse before inspecting it, and an owner's failed
// fact read must leave the assignment unread for a later successful retry.
func TestBuilderAssignmentChecksOwnershipBeforeFolderFacts(t *testing.T) {
	t.Parallel()
	_, workspace := productionBuildProject(t, "apps/shop", reviewEval)
	cp := newBuildControlPlane(t, Options{WorkspaceDir: workspace})
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	before := readBuildFile(t, cp, "chg")
	makeBuildFixtureBuilderCopy(t, cp)
	_, folder, _, err := builderSlotCopyFolder(t.Context(), workspace, 0)
	require.NoError(t, err)
	parent := filepath.Dir(folder)
	saved := filepath.Join(t.TempDir(), "saved-apps")
	require.NoError(t, os.Rename(parent, saved))
	require.NoError(t, os.Symlink(filepath.Dir(workspace), parent))

	for _, tc := range []struct {
		name    string
		caller  context.Context
		refusal string
	}{
		{name: "missing principal", caller: t.Context(), refusal: "authenticated principal is required"},
		{name: "owner with unavailable facts", caller: asCaller("alice@example.com", CallerBuilder),
			refusal: "outside source directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := getBuilderMaterial(cp, tc.caller)
			assert.ErrorContains(t, err, tc.refusal)
			assert.Equal(t, before, readBuildFile(t, cp, "chg"),
				"a refused read must not consume the assignment")
		})
	}
	other, err := builderStateForTest(cp, asCaller("bob@example.com", CallerBuilder))
	require.NoError(t, err, "another owner's read must not inspect the folder")
	assert.Equal(t, genhighbay.BuilderWorkKindNoWork, other.kind)

	require.NoError(t, os.Remove(parent))
	require.NoError(t, os.Rename(saved, parent))
	read, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	assert.True(t, read.Read, "the same assignment can be read after the filesystem is repaired")
}
