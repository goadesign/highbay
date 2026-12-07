// These tests bind each test source's missing-build goal to its real transports.
package controlplane

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBuilderCopyV1NoBuildRefusals keeps stored-evaluator recovery independent
// of test-writer acceptance. Both owning entries refuse before accepting a run
// or approval, and preserve another change's open record.
func TestBuilderCopyV1NoBuildRefusals(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		profile := "written"
		if stored {
			profile = "stored"
		}
		for _, missing := range []string{"no open build", "another change's build"} {
			t.Run(profile+"/"+missing, func(t *testing.T) {
				cp, card, build, candidate, _ := builderCopyV1Fixture(t, stored)
				suite := build.TestWriter.Commit
				if stored {
					suite = verifierRuns(cp.verifier).Plan.SuiteCommit
				}
				target := &promotionTargetStub{artifacts: map[string]string{"shop": strings.Repeat("a", 64)}}
				target.report = passingReport(t, card.RequestRevision, candidate, reportSpec{
					SuiteID: "shop", SuiteCommit: suite, Environment: "test", Artifacts: target.artifacts,
				})
				cp.promotionTarget = target
				run := writeTargetVerificationFixture(t, cp, build, target.report)
				beforeRuns, err := os.ReadDir(cp.runsDir)
				require.NoError(t, err)
				open := filepath.Join(cp.cards.dir, openBuildRecordFile)
				var savedOpen []byte
				if missing == "no open build" {
					require.NoError(t, os.Remove(open))
				} else {
					other := buildableChange(t, cp, "other")
					saveAssignedBuildFixture(t, cp, other)
					var err error
					savedOpen, err = os.ReadFile(open)
					require.NoError(t, err)
				}
				before, err := os.ReadFile(cp.cards.path(card.ChangeID))
				require.NoError(t, err)
				want := fmt.Sprintf("change %q has no build with a test writer, so no tests are accepted for revision %s: the user starts a build on the views page", card.ChangeID, card.RequestRevision)
				if stored {
					want = fmt.Sprintf("change %q has no build for revision %s: the user starts a build on the views page", card.ChangeID, card.RequestRevision)
				}
				server := roleServer(t, cp)
				for _, operation := range []struct{ tool, caller, path, body string }{
					{"verify_change", "builder", "/changes/" + card.ChangeID + "/verifications", fmt.Sprintf(`{"change_id":%q,"request_revision":%q,"candidate_commit":%q}`, card.ChangeID, card.RequestRevision, candidate)},
					{"approve_merge", "user", "/changes/approve", fmt.Sprintf(`{"change_id":%q,"request_revision":%q,"candidate_commit":%q,"report_digest":%q,"target_id":%q,"run_id":%q}`,
						card.ChangeID, card.RequestRevision, candidate, target.report.Digest, run.StoryContext.TargetID, run.RunID)},
				} {
					t.Run(operation.tool, func(t *testing.T) {
						// HTTP's verify body has no change_id: it belongs in the path.
						httpBody := operation.body
						if operation.tool == "verify_change" {
							httpBody = fmt.Sprintf(`{"request_revision":%q,"candidate_commit":%q}`, card.RequestRevision, candidate)
						}
						name, message := "no_build", want
						if operation.tool == "approve_merge" && missing == "another change's build" {
							name, message = "conflict", "This run's build is closed. Its evidence remains available."
						}
						status, body := httpCall(t, server.URL, operation.caller, http.MethodPost, operation.path, httpBody)
						assert.Equal(t, http.StatusConflict, status, body)
						var refusal struct{ Name, Message string }
						require.NoError(t, json.Unmarshal([]byte(body), &refusal))
						assert.Equal(t, name, refusal.Name)
						assert.Equal(t, message, refusal.Message)
						failure, _ := mcpToolCall(t, server.URL, operation.caller, operation.tool, operation.body)
						assert.Contains(t, failure, message)
						if stored {
							assert.NotContains(t, body+failure, "test writer")
							assert.NotContains(t, body+failure, "accepted")
						}
						after, err := os.ReadFile(cp.cards.path(card.ChangeID))
						require.NoError(t, err)
						assert.Equal(t, before, after, "refusals save no approval or card changes")
						entries, err := os.ReadDir(cp.runsDir)
						require.NoError(t, err)
						assert.Equal(t, beforeRuns, entries, "refusals accept no run")
						if savedOpen == nil {
							_, err := os.Stat(open)
							assert.ErrorIs(t, err, os.ErrNotExist)
						} else {
							after, err := os.ReadFile(open)
							require.NoError(t, err)
							assert.Equal(t, savedOpen, after)
						}
					})
				}
			})
		}
	}
}
