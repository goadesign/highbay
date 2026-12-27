// This file checks change detection against the build owner's public rendering.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestChangeVersionFollowsBuildReadsAndReports exercises real assignment APIs
// and build starts while the card itself stays unchanged. The waiting read must
// name exactly the version a subsequent list returns.
func TestChangeVersionFollowsBuildReadsAndReports(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	writer := asCaller("alice@example.com", CallerTestWriter)
	card := buildableChange(t, cp, "chg")
	before, err := cp.ListChanges(user)
	require.NoError(t, err)
	cases := []struct {
		name    string
		changed bool
		run     func() error
	}{
		{name: "start", changed: true, run: func() error {
			saveAssignedBuildFixture(t, cp, card)
			makeBuildFixtureBuilderCopy(t, cp)
			return nil
		}},
		{name: "build read", run: func() error {
			build, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
			if assert.NoError(t, err) {
				started, ok := build.Build.AsStarted()
				if assert.True(t, ok) {
					assert.False(t, started.Builder.Read)
					assert.False(t, started.TestWriter.Read)
				}
			}
			return err
		}},
		{name: "builder full read", changed: true, run: func() error {
			_, err := getBuilderMaterial(cp, builder)
			return err
		}},
		{name: "builder reread", run: func() error {
			_, err := getBuilderMaterial(cp, builder)
			return err
		}},
		{name: "writer full read", changed: true, run: func() error {
			_, err := getTestWriterOutcome(cp, writer)
			return err
		}},
		{name: "writer reread", run: func() error {
			_, err := getTestWriterOutcome(cp, writer)
			return err
		}},
		{name: "same revision starts again", changed: true, run: func() error {
			saveAssignedBuildFixture(t, cp, card)
			return nil
		}},
		{name: "writer read after restart", changed: true, run: func() error {
			_, err := getTestWriterOutcome(cp, writer)
			return err
		}},
		// Reporting comes last: the real worker then owns the copy turn while
		// this test's stand-in waits for Close; restarting is proved above.
		{name: "report", changed: true, run: func() error {
			makeBuildFixtureTesterCopy(t, cp)
			_, err := cp.ReportTestsFinished(writer, &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", RequestRevision: card.RequestRevision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.run())
			after, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, before.Changes, after.Changes, "build effects do not save the card")
			if tc.changed {
				assert.NotEqual(t, before.Version, after.Version)
				waited, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: before.Version})
				require.NoError(t, err)
				assert.Equal(t, after.Version, waited.Version)
			} else {
				assert.Equal(t, before.Version, after.Version)
			}
			again, err := cp.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, after, again, "reading the list does not mark assignments read")
			before = after
		})
	}
}

// TestChangeVersionReadsOnlyOwnersBuilds checks that another owner's saves and
// unreadable build do not affect this owner, while this owner's unreadable
// project build history (one file per project, so no single change can be
// blamed) no longer refuses the list: the changes still list, one
// unattributed unreadable row appears, and the span keeps the cause.
func TestChangeVersionReadsOnlyOwnersBuilds(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := newBuildControlPlane(t, Options{TracerProvider: provider})
	user := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	before, err := cp.ListChanges(user)
	require.NoError(t, err)
	saveProposedCardFixture(t, cp, "bob@example.com", "bob", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	bobBuild := strings.TrimSuffix(cp.cards.path("bob"), ".json") + ".build.json"
	require.NoError(t, os.WriteFile(bobBuild, []byte(`{} {}`), 0o600))
	after, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	// Trailing data damages the record even when a removed field is harmless.
	require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, openBuildRecordFile), []byte(`{} {}`), 0o600))
	damaged, err := cp.ListChanges(user)
	require.NoError(t, err, "an unreadable build history no longer refuses the whole list")
	require.Len(t, damaged.Changes, 1)
	assert.Equal(t, "chg", damaged.Changes[0].ChangeID, "the readable change still lists")
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.Unreadable, 1, "one unattributed unreadable row names the lost build history")
	assert.Nil(t, workspace.Unreadable[0].ChangeID, "the project build file cannot be attributed to one change")
	require.NotNil(t, workspace.Unreadable[0].Summary)
	assert.Contains(t, *workspace.Unreadable[0].Summary, "starting the next build keeps the old file aside")
	_, err = cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: before.Version})
	require.NoError(t, err)
	spans := exporter.GetSpans().Snapshots()
	failed := spans[len(spans)-1]
	assert.Equal(t, codes.Error, failed.Status().Code)
	require.Len(t, failed.Events(), 1)
	var cause string
	for _, attr := range failed.Events()[0].Attributes {
		if attr.Key == "exception.message" {
			cause = attr.Value.AsString()
		}
	}
	assert.Contains(t, cause, "trailing data")
}

// TestStartBuildSetsAsideUnreadableBuildHistory checks that starting a build
// over an unreadable saved build history renames the old file aside (its
// bytes kept) and starts a new build that saves and reads back, instead of
// the project being unable to start any build again.
func TestStartBuildSetsAsideUnreadableBuildHistory(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Team.Owner = "alice@example.com"
	})
	user := asCaller("alice@example.com", CallerUser)
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	useStudioTwoServiceGeneration(t, cp)

	corrupt := []byte(`{} {}`)
	require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, openBuildRecordFile), corrupt, 0o600))

	target, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: card.RequestRevision})
	require.NoError(t, err, "starting a build sets the unreadable history aside instead of refusing")
	require.NotNil(t, target)

	aside, err := filepath.Glob(filepath.Join(cp.cards.dir, openBuildRecordFile+".unreadable-*"))
	require.NoError(t, err)
	require.Len(t, aside, 1, "the old history is kept aside under a new name")
	kept, err := os.ReadFile(aside[0])
	require.NoError(t, err)
	assert.Equal(t, corrupt, kept, "the set-aside bytes are the unreadable bytes")

	build, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.NotEqual(t, genhighbay.ChangeBuildStateKindNotStarted, build.Build.Kind(), "the new build saved and reads back")
}

// TestChangeVersionUsesRenderedBuild checks that the version notices when the
// ready agreement enters a target, then notices when that build becomes usable.
// A change to a field no view reads leaves the version the same.
func TestChangeVersionUsesRenderedBuild(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "chg")
	missing, err := cp.ListChanges(user)
	require.NoError(t, err)
	ready, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, ready.ReadyAgreements, 1)
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderOnly)
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	unusable, err := cp.ListChanges(user)
	require.NoError(t, err)
	recorded, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, recorded.ReadyAgreements, "the agreement already belongs to the saved target")
	assert.Nil(t, unusable.OpenBuild, "the build cannot run without its evaluator")
	assert.NotEqual(t, missing.Version, unusable.Version, "the agreement placement changed")
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.ChangeBuildStateKindNotStarted, read.Build.Kind())

	saved.Roles = buildRolesBuilderAndTestWriter

	require.NoError(t, cp.cards.saveOpenBuild(saved))
	usable, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.NotEqual(t, unusable.Version, usable.Version)
	before, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
	require.NoError(t, err)
	saved.DesignCommit = strings.Repeat("e", 40)
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	after, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, before, after)
	unchanged, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, usable, unchanged, "only the canonical build result contributes")
}
