// These tests cover what happens to unfinished Design updates when the person
// declines a proposal and keeps the agreed design.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// declineBefore is the version the agreed design replaced.
	declineBefore = "before"
	// declineAgreed is the version in force.
	declineAgreed = "agreed"
	// declineEarlier is a proposal the person declined before this one.
	declineEarlier = "earlier proposal"
	// declineStep is an earlier version of the declined proposal.
	declineStep = "proposal step"
	// declineLatest is the version the person declines.
	declineLatest = "proposal"
)

// TestDeclineEndsUpdatesMadeOnProposals checks where each kind of unfinished
// update started. Updates made on a proposal end, whether or not the Architect
// has taken them. Updates to the agreed design return to the queue.
func TestDeclineEndsUpdatesMadeOnProposals(t *testing.T) {
	t.Parallel()
	edit := func(from genhighbay.DesignTextSource) genhighbay.DesignUpdate {
		return genhighbay.DesignUpdate{
			Base: &genhighbay.DesignTextOrigin{From: from},
			Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
				Path: "docs/design/notes.md", Markdown: "# Notes\n",
			}),
		}
	}
	at := func(revision string) genhighbay.DesignTextSource { return designRevisionBase(revision).From }
	after := func(update string) genhighbay.DesignTextSource {
		return genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: update})
	}
	onVersion := func(revision string, input genhighbay.DesignUpdateEdit) genhighbay.DesignUpdate {
		return genhighbay.DesignUpdate{Base: designRevisionBase(revision), Input: input}
	}
	undo := func(target string) genhighbay.DesignUpdate {
		return onVersion(declineLatest, genhighbay.NewDesignUpdateEditUndo(
			&genhighbay.DesignUpdateEditBranchUndo{TargetUpdateID: target}))
	}
	restore := genhighbay.NewDesignUpdateEditRestore(&genhighbay.DesignUpdateEditBranchRestore{TargetRevision: declineBefore})
	refresh := genhighbay.NewDesignUpdateEditProjectRefresh(&genhighbay.DesignUpdateEditBranchProjectRefresh{})
	removal := genhighbay.NewDesignUpdateEditResolveRemoval(&genhighbay.DesignUpdateEditBranchResolveRemoval{Action: "keep"})
	for _, tc := range []struct {
		name string
		item genhighbay.DesignUpdate
		ends bool
	}{
		{name: "edit of the declined version", item: edit(at(declineLatest)), ends: true},
		{name: "edit of an earlier step of the proposal", item: edit(at(declineStep)), ends: true},
		{name: "edit of a proposal declined earlier", item: edit(at(declineEarlier)), ends: true},
		{name: "edit of the agreed design", item: edit(at(declineAgreed))},
		{name: "edit of a version before the agreement", item: edit(at(declineBefore))},
		{name: "edit of an update applied to the agreed design", item: edit(after("applied on agreed")), ends: true},
		{name: "edit of an update applied before the agreement", item: edit(after("applied before"))},
		{name: "edit of a stopped edit of the agreed design", item: edit(after("stopped edit"))},
		{name: "edit of a stopped edit of the proposal", item: edit(after("stopped proposal edit")), ends: true},
		{name: "edit that continues two stopped edits of the proposal", item: edit(after("second stopped edit")), ends: true},
		{name: "undo of an update in the agreed design", item: undo("applied before")},
		{name: "undo of an update in the proposal", item: undo("applied on proposal"), ends: true},
		{name: "undo of an update in a proposal declined earlier", item: undo("applied on an earlier proposal"), ends: true},
		{name: "undo of the first update after the agreement", item: undo("applied on agreed"), ends: true},
		{name: "undo of an agreed update whose result was proposed again", item: undo("applied before, proposed again")},
		{name: "restore from the proposal", item: onVersion(declineLatest, restore), ends: true},
		{name: "restore from the agreed design", item: onVersion(declineAgreed, restore)},
		{name: "project refresh of the proposal", item: onVersion(declineLatest, refresh), ends: true},
		{name: "project refresh of the agreed design", item: onVersion(declineAgreed, refresh)},
		{name: "answer about a Decision the proposal removed", item: onVersion(declineLatest, removal), ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, taken := range []bool{false, true} {
				update := savedDesignUpdate{Item: tc.item}
				update.Item.UpdateID = "unfinished"
				update.Item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
				if taken {
					update.AppliedFrom = declineLatest
					update.Item.Status = genhighbay.NewDesignUpdateStateApplying(&genhighbay.DesignUpdateApplying{})
				}
				settled, retired := declineWith(t, update)
				require.Len(t, settled, 1)
				got := settled[0]
				assert.Equal(t, tc.item.Input, got.Item.Input, "History keeps the submitted input")
				assert.Equal(t, tc.item.Base, got.Item.Base)
				if tc.ends {
					assert.Equal(t, genhighbay.DesignUpdateStateKindCancelled, got.Item.Status.Kind(), "taken: %t", taken)
				} else {
					assert.Equal(t, genhighbay.DesignUpdateStateKindPending, got.Item.Status.Kind(), "taken: %t", taken)
					assert.Empty(t, got.AppliedFrom)
					assert.Equal(t, taken, got.ReturnID != "", "only a taken update is a new Architect task")
				}
				if !tc.ends && !taken {
					assert.Empty(t, retired)
					continue
				}
				require.Len(t, retired, 1)
				assert.Equal(t, update, *retired[0], "the caller releases the earlier assignment")
			}
		})
	}
}

// TestDeclineKeepsRequestsAboutTheAgreedDesign checks an edit of the agreed
// design that waits for the person, or already has their reply. A request about
// the agreed design stays. One about the proposal goes back to the Architect.
func TestDeclineKeepsRequestsAboutTheAgreedDesign(t *testing.T) {
	t.Parallel()
	question := genhighbay.NewDesignUpdateObstacleOpenedQuestion(
		&genhighbay.DesignUpdateObstacleBranchOpenedQuestion{QuestionID: "receipt", Prompt: "Where should it go?"})
	blocked := genhighbay.NewDesignUpdateObstacleCannotApply(
		&genhighbay.DesignUpdateObstacleBranchCannotApply{Reason: "The section is missing."})
	overlap := func(revision string) genhighbay.DesignUpdateObstacle {
		return genhighbay.NewDesignUpdateObstacleConflict(&genhighbay.DesignOverlapReview{RequestRevision: revision})
	}
	unreadable := func(revision string) genhighbay.DesignUpdateObstacle {
		return genhighbay.NewDesignUpdateObstacleConflictUnavailable(
			&genhighbay.DesignOverlapUnavailable{RequestRevision: revision, Reason: "The file is not text."})
	}
	reply := func(revision string) *genhighbay.DesignAnswer {
		return &genhighbay.DesignAnswer{
			DecisionKey: "receipt", Answer: "Keep it with the order.", Selection: "custom_answer", SeenRevision: revision,
		}
	}
	for _, tc := range []struct {
		name string
		// attention is what the update waits for. Empty means pending.
		attention *genhighbay.DesignUpdateObstacle
		takenOn   string
		reply     *genhighbay.DesignAnswer
		approved  string
		// unchanged reports an update that decline leaves exactly as saved.
		unchanged bool
	}{
		{name: "question on the agreed design", attention: &question, takenOn: declineAgreed, unchanged: true},
		{name: "question on the proposal", attention: &question, takenOn: declineLatest},
		{name: "problem on the agreed design", attention: &blocked, takenOn: declineAgreed, unchanged: true},
		{name: "problem on the proposal", attention: &blocked, takenOn: declineStep},
		{name: "overlap with the agreed design", attention: new(overlap(declineAgreed)), unchanged: true},
		{name: "overlap with the proposal", attention: new(overlap(declineLatest)), takenOn: declineAgreed},
		{name: "unreadable overlap with the agreed design", attention: new(unreadable(declineAgreed)), unchanged: true},
		{name: "unreadable overlap with the proposal", attention: new(unreadable(declineLatest))},
		{name: "reply on the agreed design", takenOn: declineAgreed, reply: reply(declineAgreed), unchanged: true},
		{name: "reply on the proposal", takenOn: declineLatest, reply: reply(declineLatest)},
		{name: "approved overlap with the agreed design", approved: declineAgreed, unchanged: true},
		{name: "approved overlap with the proposal", approved: declineLatest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			update := savedDesignUpdate{
				AppliedFrom: tc.takenOn,
				Item: genhighbay.DesignUpdate{
					UpdateID: "unfinished", AcceptedAt: "2027-01-01T00:00:00Z", Source: "document",
					Base:   designRevisionBase(declineAgreed),
					Input:  genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{Path: "notes.md"}),
					Reply:  tc.reply,
					Status: genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{}),
				},
			}
			if tc.attention != nil {
				update.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(
					&genhighbay.DesignUpdateAttention{Attention: *tc.attention})
			}
			if tc.approved != "" {
				update.ApprovedOverlap = &genhighbay.DesignOverlapReview{RequestRevision: tc.approved}
			}
			settled, retired := declineWith(t, update)
			if tc.unchanged {
				assert.Equal(t, []savedDesignUpdate{update}, settled)
				assert.Empty(t, retired)
				return
			}
			require.Len(t, retired, 1)
			assert.Equal(t, update, *retired[0])
			got := settled[0]
			assert.Equal(t, genhighbay.DesignUpdateStateKindPending, got.Item.Status.Kind())
			assert.Equal(t, tc.attention != nil, got.ReturnID != "")
			assert.Nil(t, got.ApprovedOverlap)
			assert.Nil(t, got.Item.Reply)
			if tc.takenOn != declineAgreed {
				assert.Empty(t, got.AppliedFrom)
			}
			if tc.reply == nil {
				assert.Len(t, settled, 1)
				return
			}
			require.Len(t, settled, 2)
			history := settled[1].Item
			assert.Equal(t, genhighbay.DesignUpdateStateKindCancelled, history.Status.Kind())
			assert.Equal(t, update.Item.AcceptedAt, history.AcceptedAt)
			assert.Equal(t, designRevisionBase(declineLatest), history.Base)
			answer, ok := history.Input.AsAnswer()
			require.True(t, ok)
			assert.Equal(t, []*genhighbay.DesignAnswer{tc.reply}, answer.Choices)
		})
	}
}

// TestDeclineReleasesTheUpdateBeingApplied follows two saved edits through a
// decline, a server restart and the Architect's next assignment. The edit made
// on the proposal ends. The edit of the agreed design starts from that design.
func TestDeclineReleasesTheUpdateBeingApplied(t *testing.T) {
	t.Parallel()
	const document = "docs/design/notes.md"
	const original = "# Notes\n\nSave the receipt.\n\nKeep it for a year.\n"
	proposed := strings.Replace(original, "Save the receipt.", "Email the receipt.", 1)
	onProposal := strings.Replace(proposed, "Email the receipt.", "Email the receipt to the buyer.", 1)
	onAgreed := strings.Replace(original, "Keep it for a year.", "Keep it for two years.", 1)
	for _, tc := range []struct {
		name string
		// proposalFirst lets the Architect take the edit of the proposal.
		proposalFirst bool
	}{
		{name: "edit of the proposal", proposalFirst: true},
		{name: "edit of the agreed design"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
				Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}}
			cp := pageControlPlane(t, opts)
			owner, guide := asCaller(studioOwner, CallerUser), asCaller(studioOwner, CallerGuide)
			evaluation := baseStudioSystemEval()
			evaluation.Decisions = nil
			firstOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("1", 32), "agreed",
				evaluation, map[string]string{document: original})
			card, err := proposeWithBriefFixture(t, cp, guide, "Record deliveries.", &genhighbay.ProposeChangePayload{
				ChangeID: "record-deliveries", StoryRefreshOpID: &firstOp, Analysis: studioCP1Analysis(),
			})
			require.NoError(t, err)
			agreed, err := confirmStudioFixture(t, cp, owner, &genhighbay.ConfirmIntentPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
				Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
			})
			require.NoError(t, err)
			secondOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("2", 32), "proposal",
				evaluation, map[string]string{document: proposed})
			revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
				ChangeID: card.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
				RevisionNote: "Email the receipt.", StoryRefreshOpID: &secondOp,
				Analysis: studioCP1RevisionAnalysis(agreed.Examples),
			}))
			require.NoError(t, err)
			require.NotNil(t, revised.ProposedRevision)
			proposal := revised.ProposedRevision.RequestRevision

			submit := func(revision, markdown string) string {
				t.Helper()
				update, err := cp.SubmitDesignUpdate(owner, &genhighbay.SubmitDesignUpdatePayload{
					ChangeID: card.ChangeID, Base: designRevisionBase(revision), Path: document,
					Markdown: markdown, IdempotencyKey: revision,
				})
				require.NoError(t, err)
				return update.UpdateID
			}
			var ended, kept string
			if tc.proposalFirst {
				ended, kept = submit(proposal, onProposal), submit(agreed.RequestRevision, onAgreed)
			} else {
				kept, ended = submit(agreed.RequestRevision, onAgreed), submit(proposal, onProposal)
			}
			take := func() *genhighbay.DesignUpdateWorkBranchApplying {
				t.Helper()
				assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
				require.NoError(t, err)
				work, ok := assignment.Work.AsApplying()
				require.True(t, ok)
				return work
			}
			old := take()
			require.Equal(t, proposal, old.RequestRevision)
			_, err = cp.DeclineRevision(owner, &genhighbay.DeclineRevisionPayload{
				ChangeID: card.ChangeID, RequestRevision: proposal,
			})
			require.NoError(t, err)
			assert.NoDirExists(t, old.InputDirectory)
			declined := mustGetChange(t, cp, owner, card.ChangeID)
			states := map[string]genhighbay.DesignUpdateStateKind{}
			for _, item := range declined.DesignUpdates.Items {
				states[item.UpdateID] = item.Status.Kind()
				if item.UpdateID == ended {
					edit, ok := item.Input.AsDocumentEdit()
					require.True(t, ok)
					assert.Equal(t, onProposal, edit.Markdown, "History keeps the submitted words")
				}
			}
			assert.Equal(t, map[string]genhighbay.DesignUpdateStateKind{
				ended: genhighbay.DesignUpdateStateKindCancelled, kept: genhighbay.DesignUpdateStateKindPending,
			}, states)

			require.NoError(t, cp.Close())
			cp = pageControlPlane(t, opts)
			next := take()
			assert.Equal(t, kept, next.UpdateID)
			assert.Equal(t, agreed.RequestRevision, next.RequestRevision)
			source, err := os.ReadFile(filepath.Join(next.InputDirectory, filepath.FromSlash(document)))
			require.NoError(t, err)
			assert.Equal(t, onAgreed, string(source), "the edit applies to the agreed words alone")
			_, err = cp.ReportDesignUpdateAttention(guide, &genhighbay.ReportDesignUpdateAttentionPayload{
				ChangeID: card.ChangeID, UpdateID: old.UpdateID, RequestRevision: proposal,
				Attention: genhighbay.NewReportedDesignUpdateObstacleCannotApply(
					&genhighbay.ReportedDesignUpdateObstacleBranchCannotApply{Reason: "The proposal is gone."}),
			})
			assertRefused(t, err, "conflict")
		})
	}
}

// TestSavedAppliedUpdateNamesTheDecision refuses a saved card whose applied
// update does not say whether the person agreed, so nothing counts by mistake.
func TestSavedAppliedUpdateNamesTheDecision(t *testing.T) {
	t.Parallel()
	for outcome, refused := range map[string]bool{
		proposalWaiting: false, proposalAgreed: false, proposalDeclined: false, "": true, "kept": true,
	} {
		err := validateSavedDesignUpdates(cardFile{DesignUpdates: []savedDesignUpdate{{
			RetryKey: "edit", Item: genhighbay.DesignUpdate{
				UpdateID: "edit", Base: designRevisionBase(declineAgreed),
				Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{}),
				Status: genhighbay.NewDesignUpdateStateApplied(
					&genhighbay.DesignUpdateStateBranchApplied{ProposalOutcome: outcome}),
			},
		}}})
		if refused {
			assert.ErrorContains(t, err, "does not say what the person decided", "outcome %q", outcome)
		} else {
			assert.NoError(t, err, "outcome %q", outcome)
		}
	}
}

// declineWith settles one unfinished update in a change with earlier updates
// on both sides of the agreement. It returns that update with any entry split
// from it, and the earlier states the caller must release.
func declineWith(t *testing.T, update savedDesignUpdate) ([]savedDesignUpdate, []*savedDesignUpdate) {
	t.Helper()
	saved := func(order uint64) savedHistoricalDesign {
		return savedHistoricalDesign{Revision: &proposedFile{DraftSeq: order}}
	}
	finished := func(id, base, appliedFrom, result, outcome string) savedDesignUpdate {
		status := genhighbay.NewDesignUpdateStateNotApplied(&genhighbay.DesignUpdateNotApplied{})
		if result != "" {
			status = genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{
				RequestRevision: result, ProposalOutcome: outcome,
			})
		}
		return savedDesignUpdate{AppliedFrom: appliedFrom, Item: genhighbay.DesignUpdate{
			UpdateID: id, Base: designRevisionBase(base), Status: status,
			Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{}),
		}}
	}
	earlier := []savedDesignUpdate{
		finished("applied before", declineBefore, declineBefore, "accepted proposal", proposalAgreed),
		// The same content was proposed again, so its ID has a later order number.
		finished("applied before, proposed again", declineBefore, declineBefore, declineStep, proposalAgreed),
		finished("applied on an earlier proposal", declineAgreed, declineAgreed, declineEarlier, proposalDeclined),
		finished("applied on agreed", declineAgreed, declineAgreed, declineStep, proposalWaiting),
		finished("applied on proposal", declineStep, declineStep, declineLatest, proposalWaiting),
		finished("stopped edit", declineAgreed, "", "", ""),
		finished("stopped proposal edit", declineStep, "", "", ""),
	}
	continued := finished("second stopped edit", "", "", "", "")
	continued.Item.Base.From = genhighbay.NewDesignTextSourceUpdate(
		&genhighbay.DesignTextSourceBranchUpdate{UpdateID: "stopped proposal edit"})
	earlier = append(earlier, continued)
	record := storedChangeCard{
		card:     &genhighbay.ChangeCard{RequestRevision: declineAgreed, Status: StatusConfirmed},
		draftSeq: 2,
		designHistory: map[string]savedHistoricalDesign{
			declineBefore: saved(1), "accepted proposal": saved(2), declineEarlier: saved(3),
			declineStep: saved(4), declineLatest: saved(5),
		},
		designUpdates: append(slices.Clone(earlier), update),
	}
	retired, err := record.settleDesignUpdatesOnDecline(declineLatest, record.revisionInForce())
	require.NoError(t, err)
	require.Equal(t, earlier, record.designUpdates[:len(earlier)], "finished updates stay in place")
	return record.designUpdates[len(earlier):], retired
}
