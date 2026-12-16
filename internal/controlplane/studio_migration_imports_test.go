// A migration must be able to repair multiple services on isolated branches.
package controlplane

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

// TestStudioBuildMigrationRepairsEachService leaves the design unchanged.
// Each Builder still has to repair its own service on an isolated branch.
// The Docker daemon is a fixture. Git assembly and import checks are real.
func TestStudioBuildMigrationRepairsEachService(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	repo, _, cp := newStudioBuildHarness(t)
	files := studioTwoServiceFiles()
	files["design/stories/flows.go"] = strings.Replace(
		files["design/stories/flows.go"], "After(\"call_ping\")\n\t\t\tInArea(\"area_alpha\")",
		"After(\"call_ping\")\n\t\t\tInArea(\"area_beta\")", 1,
	)
	mod, sum := studioManifests(t)
	evaluation, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: files, Manifests: map[string]string{"go.mod": mod, "go.sum": sum},
	})
	require.NoError(t, err)
	project := maps.Clone(files)
	const misplaced = "services/beta/clients/legacy.go"
	project[misplaced] = "package clients\n"
	inventory := importguard.Inventory{}
	for _, key := range []string{"alpha", "beta"} {
		inventory[key] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(key), ServicePackage: "gen/" + key,
			Generated: []string{}, Clients: []string{},
		}
		project["services/"+key+"/handler.go"] = "package " + key + "\nimport _ \"example.com/studiobuild/shared\"\n"
	}
	raw, err := json.Marshal(inventory)
	require.NoError(t, err)
	project[importguard.InventoryPath] = string(raw)
	project["shared/state.go"] = "package shared\n"
	writeWorkspaceFiles(t, repo, project)
	productionBuildGit(t, repo, append([]string{"add", "--"}, slices.Sorted(maps.Keys(project))...)...)
	productionBuildGit(t, repo, "commit", "-m", "Share state across services")
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	commit := genhighbay.RepositoryCommit(head)
	target := adoptionTarget{
		Directory: repo, Device: cp.boundWorkspaceDev, Inode: cp.boundWorkspaceIno,
		Class: repoclass.ClassGoaGoldenPath, Commit: commit, Module: "example.com/studiobuild",
	}
	opID := strings.Repeat("ab", 16)
	snapshot := filepath.Join(cp.checkWorkDir, opID, "snapshot")
	require.NoError(t, os.MkdirAll(snapshot, 0o700))
	require.NoError(t, exportCommitToDir(t.Context(), repo, head, snapshot))
	unparsable, err := captureServiceImports(t.Context(), snapshot, filepath.Dir(snapshot))
	require.NoError(t, errors.Join(unparsable, err))
	_, err = cp.saveCheckedAdoption(savedAdoption{
		BaselineTarget: target,
		Baseline:       &genhighbay.BaselineCheck{OpID: opID, Commit: commit, ModulePath: target.Module, State: "passed"},
	})
	require.NoError(t, err)
	feature := briefRecord{
		Owner: studioOwner, ChangeID: "feature", SubmissionKey: "feature", SubmittedAt: time.Now(),
		Brief: "Add a report.", Attachments: []briefAttachment{},
		Delivery: &briefDelivery{
			briefRepositoryScope: briefRepositoryScope{
				Commit: commit, Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
			},
			State:     "queued",
			Migration: &repositoryMigration{Repo: repo, Ref: "refs/heads/main", Target: target, Notice: "sent"},
		},
	}
	require.NoError(t, cp.cards.saveBrief(feature, nil))
	card := confirmStudioChange(t, cp, migrationChangeID(feature), head, files, mod, evaluation.DesignDeps, evaluation)
	user := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, started.Build.Slices, 2)

	// A target that dropped the migration or beta's assignment must check
	// beta strictly, even if the preceding target could defer those files.
	cp.mu.RLock()
	build, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	next := build.sliceCheckTarget()
	for _, change := range []func(*buildTargetTransition){
		func(t *buildTargetTransition) { t.Agreements = []buildAgreement{{ChangeID: feature.ChangeID}} },
		func(t *buildTargetTransition) { t.Services = []string{"alpha"} },
		func(t *buildTargetTransition) { t.ProjectBranch = "other" },
		func(t *buildTargetTransition) { t.ProjectCommit = t.BaseCommit },
	} {
		different := next
		change(&different)
		known, err := cp.sliceServiceImports(user, repo, "", different, "alpha")
		require.NoError(t, err)
		assert.Empty(t, known)
	}
	// A sibling's original import can wait. Its new import, a changed client
	// file and a file outside both services must still fail this check.
	deferred, err := cp.sliceServiceImports(user, repo, "", next, "alpha")
	require.NoError(t, err)
	changed := t.TempDir()
	writeWorkspaceFiles(t, changed, map[string]string{
		"go.mod": mod, misplaced: "package clients\nvar Changed bool\n",
		"services/beta/handler.go":  project["services/beta/handler.go"] + "import _ \"example.com/studiobuild/other\"\n",
		"services/unknown/extra.go": "package unknown\n",
	})
	findings, err := importguard.CheckService(user, changed, nil, inventory, "alpha", nil, deferred)
	require.NoError(t, err)
	var refused []string
	for _, finding := range findings {
		refused = append(refused, finding.File)
	}
	assert.ElementsMatch(t, []string{misplaced, "services/beta/handler.go", "services/unknown/extra.go"}, refused)

	builder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	for _, key := range []string{"alpha", "beta"} {
		assignment, err := getBuilderMaterial(cp, builder)
		require.NoError(t, err)
		require.Equal(t, key, *assignment.ServiceKey)
		folder := assignment.WorkingFolder
		file := "services/" + key + "/handler.go"
		check, err := cp.CheckProject(builder)
		require.NoError(t, err)
		assert.False(t, requireCheckCompleted(t, check).Passed, "the Builder must fix its own import")
		writeWorkspaceFiles(t, folder, map[string]string{file: "package " + key + "\n"})
		paths := []string{file}
		if key == "beta" {
			require.NoError(t, os.Remove(filepath.Join(folder, misplaced)))
			paths = append(paths, misplaced)
		}
		productionBuildGit(t, folder, append([]string{"commit", "-m", "Remove shared state", "--"}, paths...)...)
		check, err = cp.CheckProject(builder)
		require.NoError(t, err)
		done := requireCheckCompleted(t, check)
		require.True(t, done.Passed, done.Message)
	}
	finished := mustStartedBuild(t, cp, user, card.ChangeID)
	require.NotNil(t, finished.TargetProgress.AssembledCommit)
	known, err := cp.approvedServiceImports(user, repo, "", head)
	require.NoError(t, err)
	require.Empty(t, known)
	require.ErrorContains(t, cp.checkStudioCandidateImports(user, repo, "", head, inventory, nil, known), "shared")
	assert.NoError(t, cp.checkStudioCandidateImports(user, repo, "", *finished.TargetProgress.AssembledCommit, inventory, nil, known))
}
