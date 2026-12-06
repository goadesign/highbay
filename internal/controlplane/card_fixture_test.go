// This file supplies explicit saved cards for tests of downstream consumers.
// Public proposal and workspace-adoption tests use their real API producers.
package controlplane

import (
	"context"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// saveBriefFixture prepares a brief with a known change ID for tests that start
// at the proposal boundary, such as tests of revision and example identities.
func saveBriefFixture(t *testing.T, cp *ControlPlane, owner, changeID, words string) {
	t.Helper()
	cp.mu.Lock()
	defer cp.mu.Unlock()
	_, exists, err := cp.cards.loadBrief(changeID)
	require.NoError(t, err)
	if !exists {
		require.NoError(t, cp.cards.saveBrief(briefRecord{
			ChangeID: changeID, Owner: owner, SubmissionKey: changeID,
			Brief: words, SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{},
		}, nil))
	}
}

// proposeWithBriefFixture supplies the existing brief assumed by proposal tests,
// then passes the input unchanged to the real proposal operation.
func proposeWithBriefFixture(
	t *testing.T, cp *ControlPlane, ctx context.Context, payload *genhighbay.ProposeChangePayload,
) (*genhighbay.ChangeCardResult, error) {
	t.Helper()
	principal, signedIn := PrincipalFromContext(ctx)
	if signedIn && genhighbay.ValidateProposeChangePayloadValue(payload) == nil &&
		strings.TrimSpace(payload.ChangeID) != "" && strings.TrimSpace(payload.Prompt) != "" {
		saveBriefFixture(t, cp, principal.ID, payload.ChangeID, payload.Prompt)
	}
	return cp.ProposeChange(ctx, payload)
}

// saveProposedCardFixture stores an authored proposal without reading a
// workspace or claiming a refresh succeeded. Callers supply its owner and
// content; tests needing evaluated metadata add their explicit snapshot before
// confirmation. Existing cards are never overwritten.
func saveProposedCardFixture(
	t *testing.T, cp *ControlPlane, owner, changeID, prompt string, analysis *genhighbay.CP1Analysis,
) *genhighbay.ChangeCardResult {
	t.Helper()
	ambiguities, examples, preserved, err := proposedCardContent(changeID, analysis, false)
	require.NoError(t, err)
	card := &genhighbay.ChangeCardResult{
		ChangeID: changeID, Status: StatusNeedsConfirmation, Prompt: prompt,
		Summary: analysis.Summary, Ambiguities: ambiguities, Examples: examples,
		PreservedBehaviors: preserved,
	}
	card.RequestRevision, err = computeCanonicalRevision(card, owner, "")
	require.NoError(t, err)
	cp.mu.Lock()
	defer cp.mu.Unlock()
	_, exists, err := cp.cards.load(changeID)
	require.NoError(t, err)
	require.False(t, exists, "the saved-card fixture must not replace another card")
	require.NoError(t, cp.cards.save(storedChangeCard{card: card, owner: owner}))
	return card
}
