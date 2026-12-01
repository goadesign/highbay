// This file tests StudioChangeItem computation across all 18 domain kinds and
// GetStudioSnapshot baseline selection across repository_head, greenfield Day-1
// proposals, unrefreshed Day-2 drafts, Day-2 proposals, confirmed Day-2 cards,
// and waiting mid-build Proposed Revisions.
package controlplane

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// TestComputeStudioChangesCoversAllLayersAndServiceContainerPropagation verifies
// deterministic added/changed/removed classification across C4, Areas, Flows,
// Steps, Branches, Examples, Services, Methods, Agents, Tools, Clients, Streams,
// Pools, and Design Docs, including marking a C4 container changed when its
// bound ServiceContract changes without modifying its C4 box metadata.
func TestComputeStudioChangesCoversAllLayersAndServiceContainerPropagation(t *testing.T) {
	t.Parallel()

	alphaKey := "alpha"
	betaKey := "beta"
	baseModel := `{
		"model": {
			"people": [{"id": "p1", "key": "user", "name": "Operator"}],
			"softwareSystems": [{
				"id": "s1",
				"key": "platform",
				"name": "Platform",
				"containers": [
					{
						"id": "c1",
						"key": "alpha",
						"name": "Alpha API",
						"technology": "Go",
						"components": [{"id": "cmp1", "key": "router", "name": "Router"}],
						"relationships": [{"id": "r1", "key": "alpha_to_beta", "sourceId": "c1", "destinationId": "c2", "description": "Calls Beta"}]
					},
					{
						"id": "c2",
						"key": "beta",
						"name": "Beta Worker",
						"technology": "Go"
					}
				]
			}]
		}
	}`
	afterModel := `{
		"model": {
			"people": [{"id": "p1", "key": "user", "name": "Site Operator"}],
			"softwareSystems": [{
				"id": "s1",
				"key": "platform",
				"name": "Platform",
				"containers": [
					{
						"id": "c1",
						"key": "alpha",
						"name": "Alpha API",
						"technology": "Go",
						"relationships": [{"id": "r1", "key": "alpha_to_gamma", "sourceId": "c1", "destinationId": "c3", "description": "Calls Gamma"}]
					},
					{
						"id": "c3",
						"key": "gamma",
						"name": "Gamma Store",
						"technology": "Go"
					}
				]
			}]
		}
	}`

	before := &designeval.SystemEvaluation{
		ModelJSON: baseModel,
		Areas: []*genhighbay.StudioAreaItem{
			{Key: "ingestion", Title: "Ingestion", OwnedState: []string{"alerts"}},
		},
		Flows: []*genhighbay.StudioFlowItem{{
			Key:       "triage",
			Title:     "Triage",
			Complete:  true,
			Decisions: []*genhighbay.StudioDecisionItem{},
			Steps: []*genhighbay.StudioFlowStepItem{
				{Key: "s1", Kind: "trigger", Summary: "Receive alert", After: []string{}, Calls: []*genhighbay.StudioFlowCallItem{}, Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{}},
				{Key: "legacy_step", Kind: "happens", Summary: "Legacy enrichment", After: []string{"s1"}, Calls: []*genhighbay.StudioFlowCallItem{}, Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{}},
			},
			Branches: []*genhighbay.StudioFlowBranchItem{
				{Label: "invalid_payload", StepKeys: []string{"s1"}},
			},
			Examples: []*genhighbay.StudioFlowExampleItem{
				{Key: "ex1", Title: "Baseline alert", Input: "in", StepValues: map[string]string{}, Expect: "ok", VerificationKind: "deterministic"},
			},
		}},
		ServiceContracts: []*genhighbay.StudioServiceContractItem{
			{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha API",
				Transports:   []string{"http"},
				AreaKeys:     []string{"ingestion"},
				OwnedState:   []string{"alerts"},
				Methods: []*genhighbay.StudioMethodSummaryItem{
					{Name: "ingest", Kind: "http", Errors: []string{}, DocSymbol: "@method:alpha.ingest"},
				},
				Agents: []*genhighbay.AgentPolicyItem{
					{AgentID: "alpha.triage_agent", MaxExecutionSeconds: 60},
				},
				AgentTools: []*genhighbay.ToolContractItem{
					{ID: "alpha.triage_agent/tools.lookup", Toolset: "tools", Name: "lookup", Description: "Lookup"},
				},
				Clients: []*genhighbay.StudioClientPackageItem{
					{CallerService: "alpha", PackageName: "beta", TargetKey: "beta", Kind: "grpc", Operations: []string{"run"}, DocSymbol: "@client:alpha.beta"},
				},
				Publishes:  []*genhighbay.StudioFlowStreamEventItem{},
				Subscribes: []*genhighbay.StudioFlowStreamEventItem{},
				Dispatches: []*genhighbay.StudioFlowPoolJobItem{},
				Processes:  []*genhighbay.StudioFlowPoolJobItem{},
			},
			{
				ServiceKey:   "beta",
				ContainerKey: &betaKey,
				Title:        "Beta Worker",
				Transports:   []string{"grpc"},
				AreaKeys:     []string{},
				OwnedState:   []string{},
				Methods:      []*genhighbay.StudioMethodSummaryItem{},
				Agents:       []*genhighbay.AgentPolicyItem{},
				AgentTools:   []*genhighbay.ToolContractItem{},
				Clients:      []*genhighbay.StudioClientPackageItem{},
				Publishes:    []*genhighbay.StudioFlowStreamEventItem{},
				Subscribes:   []*genhighbay.StudioFlowStreamEventItem{},
				Dispatches:   []*genhighbay.StudioFlowPoolJobItem{},
				Processes:    []*genhighbay.StudioFlowPoolJobItem{},
			},
		},
		PulseStreams: []*genhighbay.StudioPulseStreamItem{
			{Key: "events", MaxLen: 1000, Topics: map[string]string{"opened": "OpenedEvent"}},
		},
		PulsePools: []*genhighbay.StudioPulsePoolItem{
			{Key: "workers", MaxQueuedJobs: 64, Jobs: map[string]string{"process": "Job"}},
		},
		StudioDocs: &genhighbay.StudioDesignDocsItem{
			MarkdownFiles: map[string]string{
				"docs/design/index.md": "# System v1\n",
				"docs/design/beta.md":  "# Beta\n",
			},
		},
	}

	updatedDesc := "Updated"
	after := &designeval.SystemEvaluation{
		ModelJSON: afterModel,
		Areas: []*genhighbay.StudioAreaItem{
			{Key: "ingestion", Title: "Ingestion", OwnedState: []string{"alerts", "dedup_keys"}},
		},
		Flows: []*genhighbay.StudioFlowItem{{
			Key:       "triage",
			Title:     "Triage",
			Complete:  true,
			Decisions: []*genhighbay.StudioDecisionItem{},
			Steps: []*genhighbay.StudioFlowStepItem{
				{Key: "s1", Kind: "trigger", Summary: "Receive deduplicated alert", After: []string{}, Calls: []*genhighbay.StudioFlowCallItem{}, Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{}},
			},
			Branches: []*genhighbay.StudioFlowBranchItem{},
			Examples: []*genhighbay.StudioFlowExampleItem{
				{Key: "ex1", Title: "Baseline alert", Input: "in", StepValues: map[string]string{}, Expect: "ok", VerificationKind: "deterministic"},
				{Key: "ex2", Title: "Duplicate spike", Input: "dup", StepValues: map[string]string{}, Expect: "deduped", VerificationKind: "deterministic"},
			},
		}},
		ServiceContracts: []*genhighbay.StudioServiceContractItem{
			{
				ServiceKey:   "alpha",
				ContainerKey: &alphaKey,
				Title:        "Alpha API",
				Transports:   []string{"http"},
				AreaKeys:     []string{"ingestion"},
				OwnedState:   []string{"alerts", "dedup_keys"},
				Methods: []*genhighbay.StudioMethodSummaryItem{
					{Name: "ingest", Kind: "http", Description: &updatedDesc, Errors: []string{}, DocSymbol: "@method:alpha.ingest"},
					{Name: "ack", Kind: "http", Errors: []string{}, DocSymbol: "@method:alpha.ack"},
				},
				Agents: []*genhighbay.AgentPolicyItem{
					{AgentID: "alpha.triage_agent", MaxExecutionSeconds: 120},
				},
				AgentTools: []*genhighbay.ToolContractItem{},
				Clients: []*genhighbay.StudioClientPackageItem{
					{CallerService: "alpha", PackageName: "gamma", TargetKey: "gamma", Kind: "grpc", Operations: []string{"put"}, DocSymbol: "@client:alpha.gamma"},
				},
				Publishes:  []*genhighbay.StudioFlowStreamEventItem{},
				Subscribes: []*genhighbay.StudioFlowStreamEventItem{},
				Dispatches: []*genhighbay.StudioFlowPoolJobItem{},
				Processes:  []*genhighbay.StudioFlowPoolJobItem{},
			},
		},
		PulseStreams: []*genhighbay.StudioPulseStreamItem{
			{Key: "events", MaxLen: 2000, Topics: map[string]string{"opened": "OpenedEvent"}},
		},
		PulsePools: []*genhighbay.StudioPulsePoolItem{},
		StudioDocs: &genhighbay.StudioDesignDocsItem{
			MarkdownFiles: map[string]string{
				"docs/design/index.md": "# System v2\n",
				"docs/design/gamma.md": "# Gamma\n",
			},
		},
	}

	changes := computeStudioChanges(before, after, nil, nil)
	got := make(map[string]string, len(changes))
	titles := make(map[string]string, len(changes))
	for _, item := range changes {
		id := item.Kind + ":" + derefStr(item.ParentKey) + "/" + item.Key
		got[id] = item.Change
		titles[id] = item.Title
	}

	assert.Equal(t, "changed", got["person:/user"])
	assert.Equal(t, "changed", got["container:platform/alpha"], "service contract edits must mark bound C4 container changed")
	assert.Equal(t, "removed", got["container:platform/beta"])
	assert.Equal(t, "Beta Worker", titles["container:platform/beta"], "removed items preserve baseline title")
	assert.Equal(t, "added", got["container:platform/gamma"])
	assert.Equal(t, "removed", got["component:alpha/router"])
	assert.Equal(t, "removed", got["relationship:/alpha_to_beta"])
	assert.Equal(t, "added", got["relationship:/alpha_to_gamma"])
	assert.Equal(t, "changed", got["area:/ingestion"])
	assert.Equal(t, "changed", got["flow:/triage"])
	assert.Equal(t, "changed", got["step:triage/s1"])
	assert.Equal(t, "removed", got["step:triage/legacy_step"])
	assert.Equal(t, "Legacy enrichment", titles["step:triage/legacy_step"])
	assert.Equal(t, "removed", got["branch:triage/invalid_payload"])
	assert.Equal(t, "added", got["example:triage/ex2"])
	assert.Equal(t, "changed", got["service:/alpha"])
	assert.Equal(t, "removed", got["service:/beta"])
	assert.Equal(t, "changed", got["method:alpha/ingest"])
	assert.Equal(t, "added", got["method:alpha/ack"])
	assert.Equal(t, "changed", got["agent:alpha/alpha.triage_agent"])
	assert.Equal(t, "removed", got["tool:alpha/alpha.triage_agent/tools.lookup"])
	assert.Equal(t, "removed", got["client:alpha/beta"])
	assert.Equal(t, "added", got["client:alpha/gamma"])
	assert.Equal(t, "changed", got["stream:/events"])
	assert.Equal(t, "removed", got["pool:/workers"])
	assert.Equal(t, "changed", got["doc:/docs/design/index.md"])
	assert.Equal(t, "removed", got["doc:/docs/design/beta.md"])
	assert.Equal(t, "added", got["doc:/docs/design/gamma.md"])
}

// TestStudioSnapshotChangesAcrossLifecycle verifies ComparedWith, BaseCommit,
// and Changes across repository_head, Day-1 greenfield proposals, unrefreshed
// Day-2 drafts, Day-2 proposals, confirmed Day-2 Change Cards (proving
// ConfirmIntent preserves baselineEval), and waiting mid-build Proposed Revisions.
func TestStudioSnapshotChangesAcrossLifecycle(t *testing.T) {
	t.Parallel()

	// 1. Greenfield repository with no prior system design -> compared_with == "none".
	repo1, _, cp1 := newStudioBuildHarness(t)
	userCtx := asCaller(studioOwner, CallerUser)
	head1 := productionBuildGit(t, repo1, "rev-parse", "HEAD")
	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	greenfield := confirmStudioChange(t, cp1, "chg-day1", head1, twoFiles, goMod, twoDeps, twoEval)
	snapDay1, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &greenfield.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "none", snapDay1.ComparedWith)
	assert.Nil(t, snapDay1.BaseCommit)
	assert.Empty(t, snapDay1.Changes)

	// 2. Commit the 2-service design to repository HEAD so the next card is a Day-2 change.
	for rel, content := range twoFiles {
		full := filepath.Join(repo1, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(repo1, "go.mod"), []byte(goMod), 0o600))
	productionBuildGit(t, repo1, "add", ".")
	productionBuildGit(t, repo1, "commit", "-m", "Commit Day-1 two-service baseline")
	day2Base := productionBuildGit(t, repo1, "rev-parse", "HEAD")

	// repository_head itself has compared_with == "none".
	headSnap, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "none", headSnap.ComparedWith)
	assert.Nil(t, headSnap.BaseCommit)
	assert.Empty(t, headSnap.Changes)

	// 3. Day-2 Change Card adding a new Example on Flow "order_checkout":
	// verify both before ConfirmIntent ("proposal") and after ConfirmIntent ("confirmed").
	day2Files := make(map[string]string, len(twoFiles))
	for k, v := range twoFiles {
		day2Files[k] = v
	}
	day2Files["docs/design/index.md"] = day2Files["docs/design/index.md"] + "\nDay-2 observability note.\n"
	day2Stories := strings.Replace(
		day2Files["design/stories/flows.go"],
		`Expect("Alpha recorded item")`,
		`Expect("Alpha recorded item with audit receipt")`,
		1,
	)
	require.NotEqual(t, day2Files["design/stories/flows.go"], day2Stories)
	day2Files["design/stories/flows.go"] = day2Stories
	goSumBytes, err := os.ReadFile(filepath.Join(repo1, "go.sum"))
	require.NoError(t, err)
	day2Eval, err := cp1.evaluator.EvaluateSystem(t.Context(), day2Files, map[string]string{
		"go.mod": goMod,
		"go.sum": string(goSumBytes),
	})
	require.NoError(t, err)

	day2Confirmed := confirmStudioChange(t, cp1, "chg-day2", day2Base, day2Files, goMod, twoDeps, day2Eval)
	snapConfirmed, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &day2Confirmed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "confirmed", snapConfirmed.SubjectKind)
	assert.Equal(t, "base_commit", snapConfirmed.ComparedWith)
	require.NotNil(t, snapConfirmed.BaseCommit)
	assert.Equal(t, day2Base, *snapConfirmed.BaseCommit)
	require.NotEmpty(t, snapConfirmed.Changes)

	foundDocChange := false
	foundExampleChange := false
	for _, ch := range snapConfirmed.Changes {
		if ch.Kind == "doc" && ch.Key == "docs/design/index.md" && ch.Change == "changed" {
			foundDocChange = true
		}
		if ch.Kind == "example" && ch.Change == "changed" {
			foundExampleChange = true
		}
	}
	assert.True(t, foundDocChange, "expected docs/design/index.md changed in confirmed Day-2 snapshot")
	assert.True(t, foundExampleChange, "expected Example changed in confirmed Day-2 snapshot")

	// 4. Unrefreshed Day-2 draft (systemEval == nil while baselineEval != nil) must
	// report compared_with == "none" rather than falsely marking baseline items removed.
	cp1.mu.Lock()
	unEvalRec, ok, loadErr := cp1.cards.load(day2Confirmed.ChangeID)
	cp1.mu.Unlock()
	require.NoError(t, loadErr)
	require.True(t, ok)
	unEvalTarget := storedRevision{card: unEvalRec.card}
	unEvalSnap := buildStudioSnapshotFromEval(
		"proposal", nil, storyRefreshStateNone, false, nil, "{}", false,
		skepticStatusDidNotRun, nil, nil, nil,
	)
	require.NoError(t, populateStudioSnapshotChanges(unEvalSnap, unEvalRec, unEvalTarget))
	assert.Equal(t, "none", unEvalSnap.ComparedWith)
	assert.Empty(t, unEvalSnap.Changes)

	// 5. Waiting mid-build Proposed Revision above a confirmed card compares
	// against the confirmed revision in force ("confirmed_revision").
	propFiles := make(map[string]string, len(day2Files))
	for k, v := range day2Files {
		propFiles[k] = v
	}
	propFiles["docs/design/alpha.md"] = propFiles["docs/design/alpha.md"] + "\nMid-build Proposed Revision note.\n"
	propSrc, err := designSourceFromModuleSnapshot(propFiles)
	require.NoError(t, err)
	propDocs := studioDesignDocsFromAuthored(propFiles)
	propEval := *day2Eval
	propEval.StudioDocs = propDocs
	propCard := *unEvalRec.card
	propCard.Status = StatusNeedsConfirmation
	propCard.ConfirmedBy = nil
	propCard.Answers = nil
	propRev, err := computeCanonicalRevisionWithDeps(&propCard, unEvalRec.owner, propSrc, twoDeps)
	require.NoError(t, err)
	propCard.RequestRevision = propRev
	unEvalRec.proposed = &storedRevision{
		card:         &propCard,
		designSource: propSrc,
		designDeps:   maps.Clone(twoDeps),
		systemEval:   &propEval,
	}
	cp1.mu.Lock()
	saveErr := cp1.cards.save(unEvalRec)
	cp1.mu.Unlock()
	require.NoError(t, saveErr)

	snapProposed, err := cp1.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &day2Confirmed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "proposal", snapProposed.SubjectKind)
	assert.Equal(t, "confirmed_revision", snapProposed.ComparedWith)
	assert.Nil(t, snapProposed.BaseCommit)
	require.Len(t, snapProposed.Changes, 1)
	assert.Equal(t, "doc", snapProposed.Changes[0].Kind)
	assert.Equal(t, "docs/design/alpha.md", snapProposed.Changes[0].Key)
	assert.Equal(t, "changed", snapProposed.Changes[0].Change)
}
