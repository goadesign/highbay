// This file checks the durable role contract and the one usable-build decision.
package controlplane

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBuilderOnlyBuildRequiresStoredSettings reopens each project's one build
// after stored verification settings are removed. Only a writer build remains
// usable, with its folder derived from the project instead of saved in the record.
func TestBuilderOnlyBuildRequiresStoredSettings(t *testing.T) {
	t.Parallel()
	for _, roles := range []string{buildRolesBuilderOnly, buildRolesBuilderAndTestWriter} {
		t.Run(roles, func(t *testing.T) {
			opts := Options{BuildCacheDir: t.TempDir(), CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(),
				Verification: &VerificationConfig{RunsDir: t.TempDir()},
				Team:         &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}},
			}
			cp := newBuildControlPlane(t, opts)
			// Several reads here return the waiting no-work outcome; keep
			// its bound short, above any plausible first-derivation time.
			cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
			card := buildableChange(t, cp, "chg")
			saved := fixtureOpenBuild(t, cp, card, roles)
			require.NoError(t, cp.cards.saveOpenBuild(saved))
			assert.Equal(t, genhighbay.WrittenTestProgressKindNotUsed,
				mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg").TestWriter.Tests.Kind())
			writersWithStored, err := getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
			require.NoError(t, err)
			assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, writersWithStored.Work.Kind(), "configured tests never give the test writer work")
			owedWithStored, err := cp.assignmentGenerations(t.Context())
			require.NoError(t, err)
			assert.True(t, owedWithStored.BuilderHasWork)
			assert.False(t, owedWithStored.TestWriterHasWork)
			assert.False(t, owedWithStored.HasWork("test_writer"))
			require.Len(t, owedWithStored.Unread, 1)
			assert.Equal(t, "builder", owedWithStored.Unread[0].Role)
			assert.NotContains(t, string(readBuildFile(t, cp, "chg")), "working_folder")
			if roles == buildRolesBuilderAndTestWriter {
				makeBuildFixtureBuilderCopy(t, cp)
			}
			require.NoError(t, cp.Close())

			opts.Verification = nil
			opts.Team = &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}
			reopened := newBuildControlPlane(t, opts)
			// The reopened reads return the waiting no-work outcome;
			// keep its bound short, above any plausible first derivation.
			reopened.assignmentWait, reopened.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
			user := asCaller("alice@example.com", CallerUser)
			builder := asCaller("alice@example.com", CallerBuilder)
			writer := asCaller("alice@example.com", CallerTestWriter)
			read, err := reopened.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "chg"})
			require.NoError(t, err)
			builders, err := builderStateForTest(reopened, builder)
			require.NoError(t, err)
			owed, err := reopened.assignmentGenerations(t.Context())
			require.NoError(t, err)
			if roles == buildRolesBuilderOnly {
				assert.Equal(t, genhighbay.ChangeBuildStateKindNotStarted, read.Build.Kind())
				assert.Equal(t, genhighbay.BuilderWorkKindNoWork, builders.kind)
				writers, err := getTestWriterOutcome(reopened, writer)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, writers.Work.Kind())
				assert.False(t, owed.BuilderHasWork)
				assert.False(t, owed.TestWriterHasWork)
				assert.Empty(t, owed.Unread)
				writers, err = getTestWriterOutcome(reopened, writer)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, writers.Work.Kind(), "a builder-only build gives the test writer no work")
				_, err = reopened.ReportTestsFinished(writer, &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", CoverageStatements: []*genhighbay.TestCoverageStatement{}})
				assertRefused(t, err, "not_found")
				return
			}
			assert.Equal(t, genhighbay.ChangeBuildStateKindStarted, read.Build.Kind())
			assert.Equal(t, genhighbay.BuilderWorkKindAssigned, builders.kind)
			writers, err := getTestWriterOutcome(reopened, writer)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, writers.Work.Kind(), "the reopened build needs the test writer")
			assert.True(t, owed.BuilderHasWork)
			assert.True(t, owed.TestWriterHasWork)
			require.Len(t, owed.Unread, 2)
			assert.Equal(t, "builder", owed.Unread[0].Role)
			assert.Equal(t, "test_writer", owed.Unread[1].Role)
			assignment, err := getTestWriterMaterial(reopened, writer)
			require.NoError(t, err)
			workspace, _, _ := reopened.currentWorkspaceTarget()
			assert.Equal(t, filepath.Join(workspace, testwriter.Folder), assignment.WorkingFolder)
			assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, assignment.Progress.Tests.Kind())
		})
	}
}

// TestBuildRoleRecordIsStrict preserves the two explicit modes without a saved
// folder and rejects the removed working_folder field rather than inferring a mode.
func TestBuildRoleRecordIsStrict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, roles string
		valid       bool
	}{
		{name: "builder only", roles: buildRolesBuilderOnly, valid: true},
		{name: "writer", roles: buildRolesBuilderAndTestWriter, valid: true},
		{name: "missing mode"}, {name: "unknown mode", roles: "automatic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := codecOpenBuild()
			saved.Roles = tc.roles
			raw, err := json.Marshal(saved)
			require.NoError(t, err)
			_, err = decodeOpenBuild(raw)
			if tc.valid {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
	for _, roles := range []string{buildRolesBuilderOnly, buildRolesBuilderAndTestWriter} {
		for _, folder := range []string{"", "relative", t.TempDir()} {
			t.Run(roles+"/removed folder "+folder, func(t *testing.T) {
				saved := codecOpenBuild()
				saved.Roles = roles
				raw, err := json.Marshal(saved)
				require.NoError(t, err)
				var fields map[string]any
				require.NoError(t, json.Unmarshal(raw, &fields))
				fields["test_writer"].(map[string]any)["working_folder"] = folder
				raw, err = json.Marshal(fields)
				require.NoError(t, err)
				decoded, err := decodeOpenBuild(raw)
				require.NoError(t, err, "a field a later build removed (working_folder) is ignored, not refused")
				assert.Equal(t, roles, decoded.Roles)
			})
		}
	}
}
