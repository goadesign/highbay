//go:build browser && (darwin || linux)

// This file exercises action links and step focus in the real browser workspace.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// TestFlowActionsInARealBrowser opens an approval action from a saved flow and
// returns to the same step. The real page reads the control plane's snapshot.
func TestFlowActionsInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	evaluation := baseStudioSystemEval()
	flow := evaluation.Flows[0]
	typ := &genhighbay.AgentToolWork{AgentID: "research.agent", Name: "Research"}
	tool := &genhighbay.ToolContract{
		ID:          "commander.triage/actions.approve_rollback",
		Name:        "approve_rollback",
		Toolset:     "commander.actions",
		Description: "Ask the responder for permission to roll back the release.",
		ArgsSchema:  `{}`, ReturnSchema: `{}`, InjectedFields: []string{},
		RequiresConfirmation: true,
		Work:                 genhighbay.NewToolWorkAgent(typ),
	}
	unused := *tool
	unused.ID, unused.Name = "commander.triage/actions.publish_summary", "publish_summary"
	unused.RequiresConfirmation = false
	evaluation.ServiceContracts[1].AgentTools = []*genhighbay.ToolContract{tool, &unused}
	step := flow.Steps[1]
	step.ByAgent = new("triage")
	step.AgentID = new("commander.triage")
	step.UsesTools = []string{"actions.approve_rollback"}
	step.RequiresConfirmation = true
	step.Summary = "Ask whether to roll back"
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("c", 32), "flow-actions", evaluation)
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), "Review the rollback proposal.", &genhighbay.ProposeChangePayload{
		ChangeID: "review-rollback", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	server := startPageServer(t, cp)
	devtools, stopBrowser := startMilestoneBrowser(t)
	defer stopBrowser()
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)
	input, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": server.server.URL, "link": pageLink,
		"flow_actions": true, "change": card.ChangeID, "revision": card.RequestRevision,
		"flow": flow.Key, "capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	inputPath := filepath.Join(t.TempDir(), "flow-actions-input.json")
	require.NoError(t, os.WriteFile(inputPath, input, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 130*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, harness, inputPath)
	cmd.Env = append(os.Environ(), "CI=true")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "flow actions browser check failed:\n%s\n%s", stderr.String(), out)
}
