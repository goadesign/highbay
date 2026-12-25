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
		name                                              string
		firstChecksOnly, landLater, offer, mismatchedBase bool
	}{
		{name: "earlier checks with later service work", firstChecksOnly: true, offer: true},
		{name: "earlier service work with later checks"},
		{name: "Git took the later service target", firstChecksOnly: true, landLater: true},
		{name: "request names the wrong generated base", mismatchedBase: true},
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
			firstRequest := passChecksTarget(t, cp, first, tc.firstChecksOnly, "a")
			if tc.mismatchedBase {
				firstRequest.Plan.BaseCommit = firstRequest.Plan.CandidateCommit
				firstRequest.StoryContext.CheckedServices = nil
				raw, err := json.Marshal(firstRequest)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(opts.RunsDir, firstRequest.RunID, "request.json"), raw, 0o600))
			}

			// Publish the successor from the same project base. The modes
			// represent the service decision after applying the agreements:
			// A+B can introduce service work or explicitly undo A's service change.
			later := numberedTargetFixture(t, cp, b, 1)
			later.StartedAt = first.StartedAt
			later.Targets[0].Agreements = append(slices.Clone(first.Targets[0].Agreements), later.Targets[0].Agreements...)
			later.Targets = append(slices.Clone(first.Targets), later.Targets...)
			laterRequest := passChecksTarget(t, cp, later, !tc.firstChecksOnly, "ab")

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
			if tc.offer {
				// This is an existing saved receipt with the exact ID and the
				// outdated whole-build checks flag. A newer passing run exists.
				legacy := projectBuilds{Finished: []finishedBuild{{
					Number: active.Current.Number, ChangeID: active.Current.ChangeID, StartedAt: active.Current.StartedAt,
					Targets: []buildTarget{active.Current.Targets[0].buildTarget, active.Current.Targets[1].buildTarget},
					Merge:   &buildMerge{TargetID: string(target), RunID: selected.RunID},
				}}}
				saveProjectTargetFixture(t, cp, legacy)
				resultPath := filepath.Join(opts.RunsDir, selected.RunID, "result.json")
				require.NoError(t, os.Rename(resultPath, resultPath+".held"))
				assertLanded(cp, true)
				saved, err := os.ReadFile(requestPath)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(requestPath, append(saved, []byte("\n{}")...), 0o600))
				assertLanded(cp, false)
				_, err = cp.RunChecksAgain(user, payload)
				assertRefusalSays(t, err, "conflict", "does not establish")
				require.NoError(t, os.Rename(requestPath, requestPath+".held"))
				assertLanded(cp, false)
				_, err = cp.RunChecksAgain(user, payload)
				assertRefusalSays(t, err, "conflict", "does not establish")
				require.NoError(t, os.WriteFile(requestPath, saved, 0o600))
				require.NoError(t, os.Rename(resultPath+".held", resultPath))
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

// passChecksTarget saves the named published target and its passing written
// suite. Service assembly uses the production commit writer on unchanged
// content, so the two target modes can have identical file trees.
func passChecksTarget(
	t *testing.T, cp *ControlPlane, build buildFile, checksOnly bool, name string,
) verifyrun.Request {
	t.Helper()
	repo, base := cp.currentWorkspaceDir(), build.testsBaseCommit()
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
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	if !checksOnly {
		saveAssembledCandidateFixture(t, cp, candidate)
		build = mustOpenBuildFile(t, cp)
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
	return writeTargetVerificationFixture(t, cp, build, report)
}
