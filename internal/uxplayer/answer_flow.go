// This scenario lets a person answer a real proposal and reopen the resulting design.
package uxplayer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// prepareAnswerFlow publishes a design with two open choices about a library hold.
func prepareAnswerFlow(ctx context.Context, ws *workspace) error {
	if err := startArchitect(ctx, ws); err != nil {
		return err
	}
	if err := ws.passBaseline(ctx); err != nil {
		return err
	}
	draft, err := ws.refresh(ctx)
	if err != nil {
		return err
	}
	if err := ws.editLibraryDraft(draft); err != nil {
		return err
	}
	story := filepath.Join(draft.DraftFolder, "design", "stories", "story.go")
	words, err := os.ReadFile(story)
	if err != nil {
		return err
	}
	prefix, flow, found := strings.Cut(string(words), "\n\tTrigger(")
	if !found {
		return errors.New("the library flow has no trigger")
	}
	const choices = `Decision("hold_window", "How long does the library hold an unclaimed reservation?", func() {
		DraftOption("One full day")
		DraftOption("Three full days")
	})
	Decision("expiry_notice", "Who should receive an expired reservation notice?", func() {
		DraftOption("The library member")
		DraftOption("The pickup desk")
	})
	`
	if err := os.WriteFile(story, []byte(prefix+"\n\t"+choices+"Trigger("+flow), 0o600); err != nil {
		return err
	}
	draft, err = ws.refresh(ctx)
	if err != nil {
		return err
	}
	begun, err := invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: "Help members understand when an unclaimed reservation expires."})
	if err != nil {
		return err
	}
	_, err = ws.guide.ProposeChange()(ctx, &genhighbay.ProposeChangePayload{
		ChangeID: begun.ChangeID, StoryRefreshOpID: draft.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Explain how reservation holds expire",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{"Members can still search the catalog."},
		},
	})
	if err != nil {
		return err
	}
	ws.run.changeID = begun.ChangeID
	ws.run.summary = "Two open choices on the saved proposal."
	return nil
}

// takeAnswerFlow claims the saved answer so the browser can offer a later change.
func takeAnswerFlow(ctx context.Context, ws *workspace) error {
	assigned, err := invoke[genhighbay.DesignUpdateAssignment](ctx, ws.guide.TakeDesignUpdate(),
		&genhighbay.TakeDesignUpdatePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	if assigned.Work.Kind() != genhighbay.DesignUpdateWorkKindApplying {
		return errors.New("the browser's answers were not available for the Architect to take")
	}
	ws.run.summary = "The Architect took the saved answers."
	return nil
}

// evaluateDraftBeforeAnswers completes an ordinary evaluation while the
// last published proposal stays available to the reader.
func evaluateDraftBeforeAnswers(ctx context.Context, ws *workspace) error {
	draft, err := prepareReservationDraft(ctx, ws, "docs/design/reservation-pickup.md",
		"# Picking up reservations\n\nMembers collect a hold at the pickup desk.\n")
	if err != nil {
		return err
	}
	ws.run.answerDraftRefresh = draft.OpID
	ws.run.summary = "The Architect evaluated the draft while the previous proposal remains published."
	return nil
}

// reviseProposalBeforeAnswers publishes the evaluated draft separately so the
// browser can receive workspace and proposal reads taken across publication.
func reviseProposalBeforeAnswers(ctx context.Context, ws *workspace) error {
	card, err := invoke[genhighbay.ChangeCard](ctx, ws.user.GetChange(),
		&genhighbay.GetChangePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	err = reviseReservationProposal(ctx, ws, card, card.RequestRevision, nil,
		ws.run.answerDraftRefresh, "Explain where members collect a reservation.")
	if err == nil {
		ws.run.summary = "The Architect revised and evaluated the proposal before answers were sent."
	}
	return err
}

// publishAnswerFlow records the result on the exact update the Architect took.
func publishAnswerFlow(ctx context.Context, ws *workspace) error {
	card, err := invoke[genhighbay.ChangeCard](ctx, ws.user.GetChange(),
		&genhighbay.GetChangePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	assigned, err := invoke[genhighbay.DesignUpdateAssignment](ctx, ws.guide.TakeDesignUpdate(),
		&genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	if err != nil {
		return err
	}
	work, ok := assigned.Work.AsApplying()
	if !ok {
		return errors.New("the Architect has no applying answer update")
	}
	draft, err := prepareReservationDraft(ctx, ws, "docs/design/reservation-holds.md",
		"# Reservation holds\n\nHold an unclaimed reservation for one full day. Notify the library member when it expires.\n")
	if err != nil {
		return err
	}
	err = reviseReservationProposal(ctx, ws, card, work.RequestRevision, &work.UpdateID,
		draft.OpID, "Document the reservation window and who gets a notice.")
	if err == nil {
		ws.run.summary = "The Architect updated the design from both saved answers."
	}
	return err
}

// prepareReservationDraft evaluates a document edit in the Architect's draft.
func prepareReservationDraft(
	ctx context.Context, ws *workspace, path, words string,
) (*genhighbay.StoryRefresh, error) {
	draft, err := ws.refresh(ctx)
	if err != nil {
		return nil, err
	}
	path = filepath.Join(draft.DraftFolder, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(words), 0o600); err != nil {
		return nil, err
	}
	return ws.refresh(ctx)
}

// reviseReservationProposal publishes the evaluated draft as a revision of
// the current proposal, completing the exact claimed answer when supplied.
func reviseReservationProposal(
	ctx context.Context, ws *workspace, card *genhighbay.ChangeCard,
	revision string, updateID, refreshID *string, note string,
) error {
	_, err := ws.guide.ReviseChange()(ctx, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: revision, Prompt: card.Prompt,
		RevisionNote: note, StoryRefreshOpID: refreshID, DesignUpdateID: updateID,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:     "Explain how reservation holds expire",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{}, Examples: []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds: []string{}, PreservedBehaviors: []string{"Members can still search the catalog."},
		},
	})
	return err
}
