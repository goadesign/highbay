//go:build browser

// This file drives the agreed-obligations step (examples and preserved
// behaviors a proposal drops or edits) in Chromium at desktop and phone
// widths in light and dark themes, capturing one-item and five-item
// revisions for design review.
package project

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testbrowser"
	"github.com/goadesign/highbay/internal/testchange"
)

// checkAgreedObligationsInBrowser seeds two agreed changes whose revisions
// drop or edit agreed acceptance examples and preserved behaviors, opens
// each proposal's agreed-obligations step, verifies the heading and rows,
// and captures the step across viewports and themes when a capture
// directory is set.
func checkAgreedObligationsInBrowser(t *testing.T) {
	executable := FindTestBrowser(t)
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	skipWithoutNodeWebSocket(t, node)
	harness, err := filepath.Abs("../../ui/testing/browser_harness.cjs")
	require.NoError(t, err)

	vp := startViewsProject(t, controlplane.Options{})
	cp := vp.cp.Load()
	require.NotNil(t, cp)
	owner := vp.state.Record.Owner
	guide := controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: owner, CallerID: "guide", Kind: controlplane.CallerGuide})
	user := controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: owner, CallerID: "user-1", Kind: controlplane.CallerUser})

	oneID, oneRevision, oneAgreed := seedObligationsChange(t, cp, guide, user,
		"Refunds up to $50 are instant.",
		[]*genhighbay.CP1AnalysisExample{{
			Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
		[]string{"Cross-tenant order lookups return 404 Not Found.", "Refund emails arrive within a minute."},
		func(agreed *genhighbay.ChangeCard) *genhighbay.CP1RevisionAnalysis {
			return &genhighbay.CP1RevisionAnalysis{
				Summary: "Refunds up to $50 are instant.", QuestionEdits: []*genhighbay.AmbiguityEdit{},
				Examples:           revisionExamples(agreed.Examples, 0),
				RemovedExampleIds:  []string{},
				PreservedBehaviors: []string{"Refund emails arrive within a minute.", "Store credit never expires."},
			}
		})
	fiveID, fiveRevision, fiveAgreed := seedObligationsChange(t, cp, guide, user,
		"Refunds over $50 need a manager.",
		[]*genhighbay.CP1AnalysisExample{
			{
				Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
				ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
			},
			{
				Scenario: "Refund over the limit", InputSummary: "Order total $50.01",
				ExpectedOutcome: "Card refund in 3 days", VerificationKind: "deterministic",
			},
			{
				Scenario: "Refund with a gift card", InputSummary: "Gift card $25.00",
				ExpectedOutcome: "Gift card refund", VerificationKind: "deterministic",
			},
		},
		[]string{
			"Cross-tenant order lookups return 404 Not Found.",
			"Refund emails arrive within a minute.",
			"Manager approvals are recorded for a year.",
		},
		func(agreed *genhighbay.ChangeCard) *genhighbay.CP1RevisionAnalysis {
			edited := revisionExamples(agreed.Examples, 0)[0]
			edited.ExpectedOutcome = "Instant store credit, emailed to the customer"
			return &genhighbay.CP1RevisionAnalysis{
				Summary: "Refunds over $50 need a manager.", QuestionEdits: []*genhighbay.AmbiguityEdit{},
				Examples:          []*genhighbay.CP1RevisionAnalysisExample{edited},
				RemovedExampleIds: []string{agreed.Examples[1].ID, agreed.Examples[2].ID},
				PreservedBehaviors: []string{
					"Manager approvals are recorded for a year.",
					"Store credit never expires.",
					"Refund notices include the order number.",
				},
			}
		})

	fiveDetail, err := cp.GetChange(guide, &genhighbay.GetChangePayload{ChangeID: fiveID})
	require.NoError(t, err)
	five := fiveDetail.Card
	require.NotNil(t, five.ProposedRevision)
	installAgreementReplacement(t, vp, cp, guide, fiveID, five.ProposedRevision)

	link, err := vp.link()
	require.NoError(t, err)
	browser := testbrowser.Start(t, executable, t.TempDir())
	facts := driveBrowser(t, node, harness, browserInput{
		DevTools: browser.DevTools(), Origin: vp.state.Origin(), Link: link, Obligations: true,
		ObligationsTargets: []obligationsTargetInput{
			{Name: "one", ChangeID: oneID, Revision: oneRevision, AgreedRevision: oneAgreed,
				Heading: "This revision changes 1 thing you agreed to", AnswerLabel: "Accept dropping it"},
			{Name: "five", ChangeID: fiveID, Revision: fiveRevision, AgreedRevision: fiveAgreed,
				Heading: "This revision changes 5 things you agreed to", ReplaceProposal: true},
		},
		CaptureDirectory: os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NotNil(t, facts.Obligations)
	require.Len(t, facts.Obligations.Captures, 2)
	assert.Equal(t, "This revision changes 1 thing you agreed to", facts.Obligations.Captures[0].Heading)
	assert.Equal(t, 1, facts.Obligations.Captures[0].Boxes)
	assert.True(t, facts.Obligations.Captures[0].HasKeep)
	assert.Equal(t, "This revision changes 5 things you agreed to", facts.Obligations.Captures[1].Heading)
	assert.Equal(t, 5, facts.Obligations.Captures[1].Boxes)
	assert.True(t, facts.Obligations.Captures[1].HasKeep)
	require.Len(t, facts.Obligations.Answered, 1)
	assert.Equal(t, "one", facts.Obligations.Answered[0].Name)
	assert.Equal(t, 0, facts.Obligations.Answered[0].Boxes, "accepting the only obligation settles the step")
	assert.False(t, facts.Obligations.Answered[0].HasKeep)
	assert.Contains(t, facts.Obligations.Answered[0].Receipt, "Cross-tenant order lookups return 404 Not Found.")
	assert.Contains(t, facts.Obligations.Answered[0].Receipt, "Accept dropping it")
	assert.NotContains(t, facts.Obligations.Answered[0].Receipt, "Store credit never expires.")
	browser.StopAndCheck(t)
}

// installAgreementReplacement lets the test publish a newer proposal while the
// reader has the saved agreement open. The newer proposal reviews the same
// earlier obligations, so the link target alone cannot identify the opener.
func installAgreementReplacement(
	t *testing.T, vp *viewsProject, cp *controlplane.ControlPlane, guide context.Context,
	changeID string, proposal *genhighbay.ProposedRevision,
) {
	t.Helper()
	upstream := *vp.handler.Load()
	var routed http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/__test/replace-agreement-proposal" {
			upstream.ServeHTTP(w, r)
			return
		}
		revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: changeID, RequestRevision: proposal.RequestRevision,
			Prompt:       "Refunds over $50 need supervisor approval.",
			RevisionNote: "Clarify who approves refunds over $50.",
			Analysis: &genhighbay.CP1RevisionAnalysis{
				Summary: "Refunds over $50 need supervisor approval.", QuestionEdits: []*genhighbay.AmbiguityEdit{},
				Examples:           revisionExamples(proposal.Examples, 0),
				RemovedExampleIds:  []string{},
				PreservedBehaviors: proposal.PreservedBehaviors,
			},
		}))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := io.WriteString(w, revised.ProposedRevision.RequestRevision); err != nil {
			t.Errorf("write replacement proposal revision: %v", err)
		}
	})
	vp.handler.Store(&routed)
}

// seedObligationsChange agrees one change from brief, examples, and preserved
// behaviors, then proposes the revision build returns. It returns the change
// ID and the proposed and agreed revisions to open.
func seedObligationsChange(
	t *testing.T, cp *controlplane.ControlPlane, guide, user context.Context,
	brief string, examples []*genhighbay.CP1AnalysisExample, preserved []string,
	build func(agreed *genhighbay.ChangeCard) *genhighbay.CP1RevisionAnalysis,
) (string, string, string) {
	t.Helper()
	begun, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: brief}))
	require.NoError(t, err)
	proposed, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: begun.ChangeID,
		Analysis: &genhighbay.CP1Analysis{
			Summary: brief, Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: examples, PreservedBehaviors: preserved,
		},
	}))
	require.NoError(t, err)
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: begun.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: begun.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: brief,
		RevisionNote: "Drop behavior the agreed revision carries.",
		Analysis:     build(agreed),
	}))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	return begun.ChangeID, revised.ProposedRevision.RequestRevision, agreed.RequestRevision
}

// revisionExamples copies the agreed examples at indexes as kept revision
// examples under their agreed IDs.
func revisionExamples(agreed []*genhighbay.AcceptanceExample, indexes ...int) []*genhighbay.CP1RevisionAnalysisExample {
	examples := make([]*genhighbay.CP1RevisionAnalysisExample, 0, len(indexes))
	for _, index := range indexes {
		example := agreed[index]
		id := example.ID
		examples = append(examples, &genhighbay.CP1RevisionAnalysisExample{
			PriorID: &id, Scenario: example.Scenario, InputSummary: example.InputSummary,
			ExpectedOutcome: example.ExpectedOutcome, VerificationKind: example.VerificationKind,
		})
	}
	return examples
}
