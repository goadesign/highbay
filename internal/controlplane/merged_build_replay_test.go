// This file proves replay uses a new build after real repository merge recognition.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMergedBuildReplayStartsFresh uses production build/copy/assignment owners
// and real Git history. The passed report is seeded, not executed verification;
// GetBuild must recognize the actual merge before StartBuild accepts replay.
func TestMergedBuildReplayStartsFresh(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		name := "written tests"
		if configured {
			name = "configured tests"
		}
		t.Run(name, func(t *testing.T) {
			cfg := verificationConfig(t)
			repo, team, cp := newStudioBuildHarness(t, func(opts *Options) {
				opts.Team.Owner = "alice@example.com"
				opts.RunsDir = cfg.RunsDir
				if configured {
					if opts.BuildCacheDir == "" {
						opts.BuildCacheDir = t.TempDir()
					}
					opts.Verification = cfg
				}
			})
			card := confirmTwoServiceBuild(t, cp, repo, "replay")
			user := asCaller("alice@example.com", CallerUser)
			first := startTwoServicePredecessor(t, cp, user, card)
			builder, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
			require.NoError(t, err)
			assert.True(t, builder.Read)
			if !configured {
				writer, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
				require.NoError(t, err)
				assert.True(t, writer.Progress.Read)
			}
			original := assembleCheckedStudioFixture(t, cp, repo, "merged implementation")
			plan := cfg.Plan
			plan.Tests = verify.TestsEvaluator
			if !configured {
				plan.Tests = verify.TestsWritten
				plan.SuiteCommit = original.testsBaseCommit()
				plan.BaseCommit = original.testsBaseCommit()
			}
			writeStudioPassFixture(t, cp, original, plan, strings.Repeat("a", 32), time.Nanosecond)
			candidate := original.AssembledCommit
			before, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
			require.NoError(t, err)
			beforeBuild, ok := before.Build.AsStarted()
			require.True(t, ok)
			require.Equal(t, genhighbay.BuildDispositionKindPassed, beforeBuild.Taking.Kind())
			productionBuildGit(t, repo, "merge", "--no-ff", "--no-edit", candidate)
			writeWorkspaceFiles(t, repo, map[string]string{"later.txt": "current branch after merge\n"})
			productionBuildGit(t, repo, "add", "--", "later.txt")
			productionBuildGit(t, repo, "commit", "--quiet", "-m", "Continue after merging")
			current := productionBuildGit(t, repo, "rev-parse", "HEAD")
			merged, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
			require.NoError(t, err)
			mergedBuild, ok := merged.Build.AsStarted()
			require.True(t, ok)
			require.Equal(t, genhighbay.BuildDispositionKindMerged, mergedBuild.Taking.Kind())
			assert.True(t, mergedBuild.InForce)
			assert.False(t, merged.DraftedBeforeDrop)
			// A follow-up adds an Example and changes a service contract on
			// top of the merged design. Both roles must get a fresh build.
			readDraftForTest(t, cp)
			updated, err := cp.UpdateDraft(agreedGuide)
			require.NoError(t, err)
			require.Empty(t, updated.ToCorrect)
			files := studioTwoServiceFiles()
			const flow = "design/stories/flows.go"
			const service = "services/alpha/design/design.go"
			require.Contains(t, files[flow], "Alpha recorded item")
			require.Contains(t, files[service], "Payload(String)")
			files[flow] = strings.Replace(files[flow], "Alpha recorded item", "Alpha recorded and confirmed item", 1)
			files[service] = strings.Replace(files[service], "Payload(String)", "Payload(String, func() { MaxLength(80) })", 1)
			writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
			refresh := mustRefreshStory(t, cp, agreedGuide)
			payload := revisionPayload(card.ChangeID, card.RequestRevision, "Confirm the recorded item.", card.Examples[0].ID)
			payload.StoryRefreshOpID = refresh.OpID
			revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, payload))
			require.NoError(t, err)
			proposal := revised.ProposedRevision
			require.NotNil(t, proposal)
			status := derefStr(proposal.SkepticStatus)
			followUp, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
				ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision,
				Answers: map[string]string{}, Examples: proposal.Examples,
				WaiveSkeptic: status == skepticStatusPending || status == skepticStatusRunning,
			})
			require.NoError(t, err)
			require.NotEqual(t, card.RequestRevision, followUp.RequestRevision)

			next, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
				ChangeID: card.ChangeID, RequestRevision: followUp.RequestRevision,
			})
			require.NoError(t, err, "a new revision after a merged build requires no replaces payload")
			assert.NotEqual(t, first.Build.StartedAt, next.Build.StartedAt)
			assert.Equal(t, followUp.RequestRevision, next.Build.RequestRevision)
			assert.False(t, next.Build.Builder.Read)
			assert.False(t, next.Build.TestWriter.Read)
			assert.Zero(t, next.Build.TestWriter.Report)
			wantTests := genhighbay.WrittenTestProgressKindAssigned
			if configured {
				wantTests = genhighbay.WrittenTestProgressKindNotUsed
			}
			assert.Equal(t, wantTests, next.Build.TestWriter.Tests.Kind())
			public, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
			require.NoError(t, err)
			publicBuild, ok := public.Build.AsStarted()
			require.True(t, ok)
			assert.Equal(t, genhighbay.BuildDispositionKindBuilding, publicBuild.Taking.Kind(), "old pass does not carry to the new build")
			cp.mu.RLock()
			saved, found, err := cp.cards.loadOpenBuild()
			cp.mu.RUnlock()
			require.NoError(t, err)
			require.True(t, found)
			assert.Equal(t, original.Number+1, saved.Number)
			assert.Equal(t, current, saved.Base)
			assert.Equal(t, followUp.RequestRevision, saved.RequestRevision)
			builder, err = getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
			require.NoError(t, err)
			assert.Equal(t, testwriter.SliceBranch(saved.Number, "alpha"), productionBuildGit(t, builder.WorkingFolder, "branch", "--show-current"))
			assert.Equal(t, saved.BaseCommits[0], productionBuildGit(t, builder.WorkingFolder, "rev-parse", "HEAD"))
			assert.Equal(t, current, productionBuildGit(t, repo, "rev-parse", saved.BaseCommits[0]+"^"))
			if !configured {
				writer, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
				require.NoError(t, err)
				assert.Equal(t, testwriter.TestsRole.Branch(saved.Number), productionBuildGit(t, writer.WorkingFolder, "branch", "--show-current"))
				assert.Equal(t, saved.BaseCommits[0], productionBuildGit(t, writer.WorkingFolder, "rev-parse", "HEAD"))
			}
			require.IsType(t, SliceBuilders{}, team.lastRegisteredFolders())
		})
	}
}

// startTwoServicePredecessor shares the starter's generated files while each
// test creates its own Build, assignments, and work branches.
func startTwoServicePredecessor(
	t *testing.T, cp *ControlPlane, user context.Context, card *genhighbay.ChangeCard,
) *singleAgreementStart {
	t.Helper()
	generate := cp.studioGenerate
	useStudioTwoServiceGeneration(t, cp)
	defer func() {
		// The view can show Ready before the server finishes the accepted start.
		cp.work.wait(buildStartWork)
		cp.studioGenerate = generate
	}()
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	stopped, _ := started.Progress.Setup.Progress.AsStopped()
	require.Equal(t, genhighbay.BuildSetupStateKindReady, started.Progress.Setup.Progress.Kind(),
		"Build setup stopped: %+v", stopped)
	return started
}

// assembleCheckedStudioFixture records passing slice checks against real
// commits and calls the assembler. It does not run the service checks.
func assembleCheckedStudioFixture(t *testing.T, cp *ControlPlane, repo, content string) buildFile {
	t.Helper()
	saved := mustOpenBuildFile(t, cp)
	require.Len(t, saved.WorkerSlots, 1)
	slot := saved.WorkerSlots[0]
	folder := filepath.Join(repo, testwriter.BuilderSlotRole(slot.Slot).Folder)
	attached := productionBuildGit(t, folder, "branch", "--show-current")
	base := saved.BaseCommits[saved.BaseGeneration]
	now := time.Now().UTC()
	for i := range saved.Slices {
		slice := &saved.Slices[i]
		branch := testwriter.SliceBranch(saved.Number, slice.ServiceKey)
		rel := filepath.Join("services", slice.ServiceKey, "fixture.txt")
		if branch == attached {
			writeWorkspaceFiles(t, folder, map[string]string{rel: content})
			productionBuildGit(t, folder, "add", "--", rel)
			productionBuildGit(t, folder, "commit", "--quiet", "-m", "Implement "+slice.ServiceKey)
			slice.SliceCommit = productionBuildGit(t, folder, "rev-parse", "HEAD")
		} else {
			slice.SliceCommit = commitStudioMutation(t, repo, base, branch, map[string]string{rel: content})
		}
		slice.State = "checked"
		slice.WorkerSlot, slice.WorkerHandle = slot.Slot, slot.Handle
		slice.BaseGeneration = saved.BaseGeneration
		slice.TreeDigest = productionBuildGit(t, repo, "rev-parse", slice.SliceCommit+":services/"+slice.ServiceKey)
		slice.ProofDigest = computeSliceProofDigest(saved.AttemptID, saved.BaseGeneration,
			slice.ServiceKey, slice.SliceCommit, slice.TreeDigest, "fixture-check")
		slice.LastCheckAt = &now
	}
	candidate, err := assembleStudioCandidate(t.Context(), repo, saved)
	require.NoError(t, err)
	saved.AssembledCommit = candidate
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, err)
	return saved
}

// writeStudioPassFixture saves a report bound to the actual assembled commit,
// selected tests, and Studio attempt. Verification execution has its own test.
func writeStudioPassFixture(
	t *testing.T, cp *ControlPlane, build buildFile, plan verify.Plan, runID string, afterStart time.Duration,
) {
	t.Helper()
	plan.RequestRevision = build.RequestRevision
	plan.CandidateCommit = build.AssembledCommit
	plan.ReportDir = filepath.Join(cp.runsDir, "reports")
	plan.WorkDir = filepath.Join(cp.runsDir, runID, "work")
	require.NoError(t, os.MkdirAll(plan.ReportDir, 0o700))
	spec := reportSpec{
		SuiteID: "studiobuild_acceptance", SuiteCommit: plan.SuiteCommit, Environment: "sim",
		Artifacts: map[string]string{"alpha": strings.Repeat("a", 64), "beta": strings.Repeat("b", 64)},
	}
	if plan.Tests == verify.TestsWritten {
		spec.PublicScenario = "ping_flow"
	}
	report := passingReport(t, plan.RequestRevision, plan.CandidateCommit, spec)
	writeStudioRunOnDisk(t, cp.runsDir, plan.ReportDir, verifyrun.Run{
		Request: verifyrun.Request{
			RunID: runID, Owner: cp.team.Owner, ChangeID: build.ChangeID,
			AcceptedAt: build.StartedAt.Add(afterStart), Plan: plan,
			StoryContext: verifyrun.StoryContext{
				State: verifyrun.StoryRecorded, BuildNumber: build.Number, BuildStartedAt: build.StartedAt,
				TargetID: build.newestAcceptedTarget().ID, BaseGeneration: &build.BaseGeneration, Stories: build.Stories,
			},
		},
		State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
}
