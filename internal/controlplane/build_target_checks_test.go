// This file verifies fresh checks against the exact target Git took.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestChecksAgainFollowsTheLandedTarget sends each target's actual commits
// through Git observation, Workspace and saving the merge. The fixture
// supplies accepted reports without compiling the services or running agents.
func TestChecksAgainFollowsTheLandedTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                                   string
		firstChecksOnly, landLater, offer, mismatchedBase, mismatchedCandidate bool
	}{
		{name: "earlier checks with later service work", firstChecksOnly: true, offer: true},
		{name: "earlier service work with later checks"},
		{name: "Git took the later service target", firstChecksOnly: true, landLater: true},
		{name: "request names the wrong generated base", mismatchedBase: true},
		{name: "request names the base as the issued candidate", mismatchedCandidate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
			repo, base := layout.workspace, layout.candidate
			// The candidate writer runs Git with the repository's own identity.
			productionBuildGit(t, repo, "config", "--local", "user.name", "Fixture")
			productionBuildGit(t, repo, "config", "--local", "user.email", "fixture@example.com")
			productionBuildGit(t, repo, "switch", "-c", "project", base)
			opts := Options{
				WorkspaceDir: repo, CardsDir: t.TempDir(), RunsDir: t.TempDir(), HighbayVersion: testHighbayVersion,
				WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
			}
			cp := newBuildControlPlane(t, opts)
			user := asCaller(agreedOwner, CallerUser)
			a, b := buildableChange(t, cp, "chg-check-a"), buildableChange(t, cp, "chg-check-b")
			first := numberedTargetFixture(t, cp, a, 1)
			firstRequest := passChecksTarget(t, cp, &first, tc.firstChecksOnly, "a")
			if tc.mismatchedBase || tc.mismatchedCandidate {
				altered := firstRequest
				if tc.mismatchedBase {
					altered.Plan.BaseCommit = altered.Plan.CandidateCommit
				} else {
					altered.Plan.CandidateCommit = altered.Plan.BaseCommit
				}
				altered.StoryContext.CheckedServices = nil
				writeChecksRequest(t, opts.RunsDir, altered)
			}

			// Publish the successor from the same project base. The modes
			// represent the service decision after applying the agreements:
			// A+B can introduce service work or explicitly undo A's service change.
			later := numberedTargetFixture(t, cp, b, 1)
			later.StartedAt = first.StartedAt
			later.BaseGeneration = 1
			later.BaseCommits[0] = first.BaseCommits[0]
			later.Targets[0].Agreements = append(slices.Clone(first.Targets[0].Agreements), later.Targets[0].Agreements...)
			later.Targets = append(slices.Clone(first.Targets), later.Targets...)
			laterRequest := passChecksTarget(t, cp, &later, !tc.firstChecksOnly, "ab")

			selected, summaryCard := firstRequest, a
			if tc.landLater {
				selected, summaryCard = laterRequest, b
			}
			target := genhighbay.BuildTargetID(selected.StoryContext.TargetID)
			payload := &genhighbay.RunChecksAgainPayload{TargetID: target}
			productionBuildGit(t, repo, "merge", "--ff-only", selected.Plan.CandidateCommit)
			withoutSuite, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.NotNil(t, withoutSuite.OpenBuild)
			assert.Empty(t, withoutSuite.Merged)
			assert.Empty(t, withoutSuite.CheckableMerges)
			_, err = cp.RunChecksAgain(user, payload)
			assertRefusalSays(t, err, "conflict", "Finish the open build")
			productionBuildGit(t, repo, "merge", "--ff-only", selected.Plan.SuiteCommit)
			requestPath := filepath.Join(opts.RunsDir, selected.RunID, "request.json")
			if tc.offer {
				// Without a readable passing run the existing Git observation
				// cannot establish the take, even when both commits are present.
				require.NoError(t, os.Rename(requestPath, requestPath+".held"))
				unproved, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				assert.NotNil(t, unproved.OpenBuild)
				assert.Empty(t, unproved.Merged)
				assert.Empty(t, unproved.CheckableMerges)
				require.NoError(t, os.Rename(requestPath+".held", requestPath))
			}
			assertLanded := func(cp *ControlPlane, offer bool) *genhighbay.WorkspaceOverview {
				t.Helper()
				view, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				assert.Nil(t, view.OpenBuild)
				require.NotEmpty(t, view.Merged)
				for _, merged := range view.Merged {
					assert.Equal(t, target, merged.TargetID)
					assert.Equal(t, selected.RunID, merged.RunID)
				}
				if offer {
					require.Len(t, view.CheckableMerges, 1)
					assert.Equal(t, target, view.CheckableMerges[0].ID)
					assert.Equal(t, []*genhighbay.BuildAgreement{{
						ChangeID: a.ChangeID, RequestRevision: a.RequestRevision,
					}}, view.CheckableMerges[0].Agreements)
					assert.Contains(t, view.AgreementSummaries, &genhighbay.AgreedChangeSummary{
						ChangeID: summaryCard.ChangeID, RequestRevision: summaryCard.RequestRevision, Summary: summaryCard.Summary,
					})
				} else {
					assert.Empty(t, view.CheckableMerges)
				}
				return view
			}
			observed := assertLanded(cp, tc.offer)
			if !tc.offer {
				_, err = cp.RunChecksAgain(user, payload)
				require.Error(t, err, "refusing fresh checks must leave the numbered build available to record")
				assertRefused(t, err, "conflict")
			}
			cp.mu.RLock()
			active, err := cp.cards.loadProjectBuilds()
			cp.mu.RUnlock()
			require.NoError(t, err)
			if !tc.landLater {
				// Earlier landings predate the saved mode. The closing worker
				// mode belongs to the later target, regardless of what landed.
				legacy := projectBuilds{Finished: []finishedBuild{{
					Number: active.Current.Number, ChangeID: active.Current.ChangeID, StartedAt: active.Current.StartedAt,
					Targets:    []buildTarget{first.Targets[0].buildTarget, later.Targets[1].buildTarget},
					Merge:      &buildMerge{TargetID: string(target), RunID: selected.RunID},
					ChecksOnly: !tc.firstChecksOnly,
				}}}
				saveProjectTargetFixture(t, cp, legacy)
				assertLanded(cp, tc.offer)
				assertLegacyRefusal := func(t *testing.T, refusal, message string) {
					t.Helper()
					assertLanded(cp, false)
					refs := productionBuildGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)")
					_, err := cp.RunChecksAgain(user, payload)
					assertRefusalSays(t, err, refusal, message)
					cp.mu.RLock()
					saved, err := cp.cards.loadProjectBuilds()
					cp.mu.RUnlock()
					require.NoError(t, err)
					assert.Nil(t, saved.Current)
					assert.Equal(t, legacy.Finished, saved.Finished)
					assert.Equal(t, refs, productionBuildGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)"))
				}
				switch {
				case tc.offer:
					resultPath := filepath.Join(opts.RunsDir, selected.RunID, "result.json")
					require.NoError(t, os.Rename(resultPath, resultPath+".held"))
					assertLegacyRefusal(t, "conflict", "does not establish")
					require.NoError(t, os.Rename(resultPath+".held", resultPath))
					_, issued, err := verifyrun.Read(opts.RunsDir, selected.RunID)
					require.NoError(t, err)
					reportPath := filepath.Join(selected.Plan.ReportDir, issued.Report.Digest+".json")
					reportBytes, err := os.ReadFile(reportPath)
					require.NoError(t, err)
					issued.Report.SuiteExit = 1
					damaged, err := json.Marshal(issued.Report)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(reportPath, damaged, 0o600))
					assertLegacyRefusal(t, "unavailable", "could not read the saved inputs")
					require.NoError(t, os.WriteFile(reportPath, reportBytes, 0o600))
					ref := "refs/heads/" + testwriter.BaseBranch(first.Number, 0)
					productionBuildGit(t, repo, "update-ref", "-d", ref, first.BaseCommits[0])
					assertLegacyRefusal(t, "conflict", "does not establish")
					require.NoError(t, publishBuildBranch(t.Context(), repo, testwriter.BaseBranch(first.Number, 0), first.BaseCommits[0]))
					saved, err := os.ReadFile(requestPath)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(requestPath, append(saved, []byte("\n{}")...), 0o600))
					assertLegacyRefusal(t, "unavailable", "could not read the saved inputs")
					require.NoError(t, os.Rename(requestPath, requestPath+".held"))
					assertLegacyRefusal(t, "conflict", "does not establish")
					require.NoError(t, os.WriteFile(requestPath, saved, 0o600))
					assertLanded(cp, true)
				case tc.mismatchedBase || tc.mismatchedCandidate:
					assertLegacyRefusal(t, "conflict", "does not establish")
				default:
					// The request points at a real generated commit, but it
					// belongs to the successor's position in the build.
					wrongTarget := selected
					wrongTarget.StoryContext.BaseGeneration = new(1)
					wrongTarget.StoryContext.CheckedServices = nil
					wrongTarget.Plan.BaseCommit, wrongTarget.Plan.CandidateCommit = laterRequest.Plan.BaseCommit, laterRequest.Plan.BaseCommit
					writeChecksRequest(t, opts.RunsDir, wrongTarget)
					assertLegacyRefusal(t, "conflict", "does not establish")
					writeChecksRequest(t, opts.RunsDir, selected)
				}
				saveProjectTargetFixture(t, cp, active)
			}

			req, result, err := verifyrun.Read(opts.RunsDir, selected.RunID)
			require.NoError(t, err)
			cp.mu.Lock()
			_, _, err = cp.recordMergeLanding(active, "", verifyrun.Run{Request: req, State: result}, &genhighbay.MergedBranch{
				Branch: "project", HeadCommit: selected.Plan.SuiteCommit,
			})
			cp.mu.Unlock()
			require.NoError(t, err)
			recorded := assertLanded(cp, tc.offer)
			assert.Equal(t, observed.ReadyAgreements, recorded.ReadyAgreements)
			assert.Equal(t, observed.AgreementSummaries, recorded.AgreementSummaries)
			assert.Equal(t, observed.CheckableMerges, recorded.CheckableMerges)

			// Reopening and losing the request leaves the already-proved
			// action and the original merged TargetID and RunID intact.
			require.NoError(t, cp.Close())
			require.NoError(t, os.Rename(requestPath, requestPath+".held"))
			cp = newBuildControlPlane(t, opts)
			assertLanded(cp, tc.offer)
			if tc.offer {
				next, err := cp.RunChecksAgain(user, payload)
				require.NoError(t, err)
				assert.Equal(t, observed.CheckableMerges[0].Agreements, next.Target.Agreements)
				assert.Equal(t, selected.Plan.SuiteCommit, next.Target.ProjectCommit)
			} else {
				_, err = cp.RunChecksAgain(user, payload)
				assertRefused(t, err, "conflict")
			}
		})
	}
}

// TestChecksAgainNeedsEveryLandedAgreement proves an older landing stays
// recorded while an exact agreement or its workflow cannot be read.
func TestChecksAgainNeedsEveryLandedAgreement(t *testing.T) {
	t.Parallel()
	layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	repo := layout.workspace
	productionBuildGit(t, repo, "config", "--local", "user.name", "Fixture")
	productionBuildGit(t, repo, "config", "--local", "user.email", "fixture@example.com")
	productionBuildGit(t, repo, "switch", "-c", "project", layout.candidate)
	opts := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), RunsDir: t.TempDir(), HighbayVersion: testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	}
	cp := newBuildControlPlane(t, opts)
	user := asCaller(agreedOwner, CallerUser)
	a, b := buildableChange(t, cp, "chg-merged-a"), buildableChange(t, cp, "chg-merged-b")
	first := numberedTargetFixture(t, cp, a, 1)
	passChecksTarget(t, cp, &first, true, "first")
	later := numberedTargetFixture(t, cp, b, 1)
	later.StartedAt, later.BaseGeneration = first.StartedAt, 1
	later.BaseCommits[0] = first.BaseCommits[0]
	later.Targets[0].Agreements = append(slices.Clone(first.Targets[0].Agreements), later.Targets[0].Agreements...)
	later.Targets = append(slices.Clone(first.Targets), later.Targets...)
	run := passChecksTarget(t, cp, &later, true, "later")
	productionBuildGit(t, repo, "merge", "--ff-only", run.Plan.SuiteCommit)
	target := later.Targets[1].buildTarget
	payload := &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(target.ID)}

	// The old worker mode belongs to the final target. A recorded landing
	// can still use it after the verification directory loses its result.
	legacy := finishedBuild{
		Number: later.Number, ChangeID: later.ChangeID, StartedAt: later.StartedAt, ChecksOnly: true,
		Targets: []buildTarget{first.Targets[0].buildTarget, target},
		Merge:   &buildMerge{TargetID: target.ID, RunID: run.RunID},
	}
	saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{legacy}})
	resultPath := filepath.Join(opts.RunsDir, run.RunID, "result.json")
	require.NoError(t, os.Rename(resultPath, resultPath+".held"))
	requestPath := filepath.Join(opts.RunsDir, run.RunID, "request.json")
	require.NoError(t, os.Rename(requestPath, requestPath+".held"))
	record := loadMetadataRecord(t, cp, a.ChangeID)
	record.systemEval = &designeval.SystemEvaluation{Outcome: designeval.OutcomeSucceeded}
	saveMetadataRecord(t, cp, record)
	record = loadMetadataRecord(t, cp, a.ChangeID)
	original := savedHistoricalDesign{Revision: revisionFileOf(record.revisionInForce())}
	require.NotNil(t, original.Revision.Evaluation)
	workflow := original.Revision.Evaluation.Workflow
	workflowPath := filepath.Join(opts.CardsDir, cardEvidenceDirectory, workflow.Digest+".json")
	replacement := *record.card
	replacement.Prompt += " Review larger refunds."
	replacement.Summary = "Review larger refunds"
	var err error
	replacement.RequestRevision, err = computeCanonicalRevisionWithDeps(
		&replacement, record.owner, record.designCommit, record.designDeps,
	)
	require.NoError(t, err)
	require.NotEqual(t, a.RequestRevision, replacement.RequestRevision)
	record.card = &replacement
	record.systemEval, record.evaluation = nil, evaluationBinding{}
	record.designHistory = map[string]savedHistoricalDesign{a.RequestRevision: original}
	saveMetadataRecord(t, cp, record)

	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, before.CheckableMerges, 1)
	want := before.CheckableMerges[0].Agreements
	assert.Equal(t, []*genhighbay.BuildAgreement{
		{ChangeID: a.ChangeID, RequestRevision: a.RequestRevision},
		{ChangeID: b.ChangeID, RequestRevision: b.RequestRevision},
	}, want)
	refs := productionBuildGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)")
	assertBlocked := func(t *testing.T, refusal string) {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.Empty(t, view.CheckableMerges)
		assert.Contains(t, view.Merged, &genhighbay.MergedChange{
			ChangeID: b.ChangeID, RequestRevision: b.RequestRevision, Summary: b.Summary,
			TargetID: genhighbay.BuildTargetID(target.ID), RunID: run.RunID,
		})
		_, err = cp.RunChecksAgain(user, payload)
		assertRefused(t, err, refusal)
		cp.mu.RLock()
		state, err := cp.cards.loadProjectBuilds()
		cp.mu.RUnlock()
		require.NoError(t, err)
		assert.Nil(t, state.Current)
		assert.Equal(t, []finishedBuild{legacy}, state.Finished)
		assert.Equal(t, refs, productionBuildGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)"))
	}

	delete(record.designHistory, a.RequestRevision)
	saveMetadataRecord(t, cp, record)
	assertBlocked(t, "conflict")

	// A's title is readable again, but its archived workflow is missing.
	record.designHistory[a.RequestRevision] = original
	saveMetadataRecord(t, cp, record)
	require.NoError(t, os.Rename(workflowPath, workflowPath+".held"))
	assertBlocked(t, "unavailable")

	require.NoError(t, os.Rename(workflowPath+".held", workflowPath))
	restored, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, before.CheckableMerges, restored.CheckableMerges)
	next, err := cp.RunChecksAgain(user, payload)
	require.NoError(t, err)
	assert.Equal(t, want, next.Target.Agreements)
	assert.Equal(t, run.Plan.SuiteCommit, next.Target.ProjectCommit)
}

// passChecksTarget saves the named published target and its passing written
// suite. Service assembly uses the production commit writer on unchanged
// content, so the two target modes can have identical file trees.
func passChecksTarget(
	t *testing.T, cp *ControlPlane, build *buildFile, checksOnly bool, name string,
) verifyrun.Request {
	t.Helper()
	repo := cp.currentWorkspaceDir()
	target := &build.Targets[len(build.Targets)-1]
	project := target.ProjectCommit
	base := productionBuildGit(t, repo, "commit-tree", project+"^{tree}", "-p", project, "-m", "Generate base "+name)
	target.BaseCommit = base
	build.BaseCommits[build.BaseGeneration] = base
	require.NoError(t, publishBuildBranch(t.Context(), repo, testwriter.BaseBranch(build.Number, build.BaseGeneration), base))
	candidate := base
	if checksOnly {
		build.Roles, build.TestWriterOnly = buildRolesTestWriterOnly, true
		build.Slices, build.WorkerSlots = nil, nil
	} else {
		var err error
		candidate, err = testwriter.CreateCandidateCommit(t.Context(), repo, base, map[string]string{"shop": base}, "Check service "+name)
		require.NoError(t, err)
		assert.NotEqual(t, base, candidate)
		assert.Equal(t, productionBuildGit(t, repo, "rev-parse", base+"^{tree}"),
			productionBuildGit(t, repo, "rev-parse", candidate+"^{tree}"))
	}
	build.AssembledCommit = candidate
	saveProjectTargetFixture(t, cp, projectBuilds{Current: build})
	if !checksOnly {
		saveAssembledCandidateFixture(t, cp, candidate)
		*build = mustOpenBuildFile(t, cp)
	}
	productionBuildGit(t, repo, "switch", "-c", "suite-"+name, candidate)
	file := "eval/acceptance/agreement_" + name + ".go"
	writeWorkspaceFiles(t, repo, map[string]string{file: "package acceptance\n"})
	productionBuildGit(t, repo, "add", file)
	productionBuildGit(t, repo, "commit", "-m", "Record the accepted suite for "+name)
	suite := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "switch", "project")
	report := passingReport(t, build.RequestRevision, candidate, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: suite, Environment: "sim", Artifacts: map[string]string{"shop": "d1"},
	})
	return writeTargetVerificationFixture(t, cp, *build, report)
}

// writeChecksRequest changes the saved request while leaving the issued
// result and report in place to test how older landings use their evidence.
func writeChecksRequest(t *testing.T, root string, req verifyrun.Request) {
	t.Helper()
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, req.RunID, "request.json"), raw, 0o600))
}
