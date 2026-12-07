// This file exercises build-owned generation before any native compiler work.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBuildGenerationRefusesBeforeWriting checks real worker readiness and
// stale-revision refusals against a previously generated builder file.
func TestBuildGenerationRefusesBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"unread", "dropped", "off branch", "stale revision", "busy"} {
		t.Run(state, func(t *testing.T) {
			_, cp, card, assignment := buildGenerationFixture(t, ".")
			working := assignment.WorkingFolder
			writeBuildDesignFixture(t, working, "design/design.go", "package design // must stay\n")
			switch state {
			case "unread":
				cp.mu.Lock()
				build, found, err := cp.cards.loadOpenBuild()
				require.NoError(t, err)
				require.True(t, found)
				build.Builder.Read = false
				require.NoError(t, cp.cards.saveOpenBuild(build))
				cp.mu.Unlock()
			case "dropped":
				build, found, err := cp.cards.loadOpenBuild()
				require.NoError(t, err)
				require.True(t, found)
				_, err = cp.DropBuild(asCaller("alice@example.com", CallerUser), &genhighbay.DropBuildPayload{
					ChangeID: card.ChangeID, StartedAt: build.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
			case "off branch":
				runGitForTest(t, working, "switch", "--quiet", "--detach")
			case "stale revision":
				record := loadMetadataRecord(t, cp, card.ChangeID)
				record.card.Prompt += " More agreed work."
				var err error
				record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
				require.NoError(t, err)
				saveMetadataRecord(t, cp, record)
			case "busy":
				cp.builderCopyTurn <- struct{}{}
				t.Cleanup(func() { <-cp.builderCopyTurn })
			}
			_, err := cp.GenerateCode(asCaller("alice@example.com", CallerBuilder), &genhighbay.GenerateCodePayload{})
			require.Error(t, err)
			switch state {
			case "unread":
				assertServiceError(t, err, "assignment_unread")
			case "dropped":
				assertServiceError(t, err, "no_build")
			case "off branch":
				var refusal *genhighbay.CopyOffBranch
				require.ErrorAs(t, err, &refusal)
				assert.Equal(t, "copy_off_branch", refusal.Name)
			case "busy":
				assertServiceError(t, err, "working_copy_busy")
			default:
				assertServiceError(t, err, "conflict")
			}
			got, err := os.ReadFile(filepath.Join(working, "design/design.go"))
			require.NoError(t, err)
			assert.Equal(t, "package design // must stay\n", string(got))
		})
	}
}

// TestBuildGenerationRefusesNestedPathLinks preserves both design and gen
// when an ordinary uncommitted directory link points at the user's project.
func TestBuildGenerationRefusesNestedPathLinks(t *testing.T) {
	t.Parallel()
	project, cp, _, assignment := buildGenerationFixture(t, "apps/shop")
	writeBuildDesignFixture(t, project, "design/design.go", "package design // user's source\n")
	writeBuildDesignFixture(t, project, "gen/keep.go", "package gen // user's generated files\n")
	parent := filepath.Dir(assignment.WorkingFolder)
	require.NoError(t, os.Rename(parent, filepath.Join(t.TempDir(), "saved-apps")))
	require.NoError(t, os.Symlink(filepath.Dir(project), parent))
	_, err := cp.GenerateCode(asCaller("alice@example.com", CallerBuilder), &genhighbay.GenerateCodePayload{})
	assertServiceError(t, err, "unprocessable")
	for name, want := range map[string]string{
		"design/design.go": "package design // user's source\n",
		"gen/keep.go":      "package gen // user's generated files\n",
	} {
		got, err := os.ReadFile(filepath.Join(project, filepath.FromSlash(name)))
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
}

// buildGenerationFixture creates a real numbered builder copy whose agreed
// design needs Goa, without invoking evaluation or generation during setup.
func buildGenerationFixture(t *testing.T, prefix string) (
	string, *ControlPlane, *genhighbay.ChangeCardResult, *genhighbay.BuilderAssignment,
) {
	t.Helper()
	return buildGenerationDesignFixture(t, prefix, buildProbeDesign)
}

// buildGenerationDesignFixture saves the caller's actual design before its
// revision/base and real builder copy are selected. Workspace-only native
// proof can use a self-contained design without changing an agreed file later.
func buildGenerationDesignFixture(t *testing.T, prefix, design string) (
	string, *ControlPlane, *genhighbay.ChangeCardResult, *genhighbay.BuilderAssignment,
) {
	t.Helper()
	repo, project := productionBuildProject(t, prefix, reviewEval)
	cp := newControlPlane(t, Options{
		WorkspaceDir: project,
		Team:         &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}},
	})
	writeBuildDesignFixture(t, project, "go.mod", "module example.com/shop\n\ngo 1.27.3\n\nrequire goa.design/goa/v3 v3.35.0\n")
	writeBuildDesignFixture(t, project, "design/design.go", design)
	runGitForTest(t, project, "add", "go.mod", "design/design.go")
	runGitForTest(t, repo, "commit", "--quiet", "-m", "Save fixture design")
	proposed := saveProposedCardFixture(t, cp, "alice@example.com", "generation",
		"Build the shop.", refundAnalysis("Build the shop."))
	record := loadMetadataRecord(t, cp, proposed.ChangeID)
	var err error
	record.designCommit = saveDesignFixture(t, cp, map[string]string{"design/design.go": design})
	record.architecture = &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}
	record.madeFrom = fixtureStoryProvenance(t, cp)
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
	card, err := cp.ConfirmIntent(asCaller("alice@example.com", CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: proposed.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	saveAssignedBuildFixture(t, cp, card)
	makeBuildFixtureBuilderCopy(t, cp)
	assignment, err := cp.GetBuilderAssignment(asCaller("alice@example.com", CallerBuilder),
		&genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	return project, cp, card, assignment
}
