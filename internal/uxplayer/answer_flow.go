// This scenario lets a person answer a real proposal and reopen the resulting design.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const (
	// reservationStoryPath names the Story file edited for the saved answers.
	reservationStoryPath = "design/stories/story.go"
	// reservationHoldsPath names the document edited for the same assignment.
	reservationHoldsPath = "docs/design/reservation-holds.md"
	// reservationHoldsText states both choices in the saved design document.
	reservationHoldsText = "# Reservation holds\n\nHold an unclaimed reservation for one full day. Notify the library member when it expires.\n"
	// holdCommitment records the person's choice of how long to hold a reservation.
	holdCommitment = `Commitment("An unclaimed reservation is held for one full day.")`
	// noticeCommitment records the person's choice of who receives the expiry notice.
	noticeCommitment = `Commitment("The library member is notified when a reservation expires.")`
)

// saveAnswerBrief gives the reader a saved request while the Architect is working.
func saveAnswerBrief(ctx context.Context, ws *workspace) error {
	if err := startArchitect(ctx, ws); err != nil {
		return err
	}
	if err := ws.passBaseline(ctx); err != nil {
		return err
	}
	nextAction, err := ws.requireAwaitingStart(ctx)
	if err != nil {
		return err
	}
	begun, err := invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: "Help members understand when an unclaimed reservation expires."})
	if err != nil {
		return err
	}
	if err := requirePersonStartAction(begun.NextAction, nextAction, "saveAnswerBrief begin_change"); err != nil {
		return err
	}
	ws.run.changeID = begun.ChangeID
	brief, err := invoke[genhighbay.ArchitectBrief](ctx, ws.guide.GetBrief(), &genhighbay.GetBriefPayload{ChangeID: begun.ChangeID})
	if err != nil {
		return err
	}
	if err := requirePersonStartAction(brief.NextAction, nextAction, "saveAnswerBrief get_brief"); err != nil {
		return err
	}
	if err := ws.setTerminalStatus(ws.guideHandle, "working"); err != nil {
		return err
	}
	_, err = ws.guide.ReportProgress()(ctx, &genhighbay.ReportProgressPayload{
		ChangeID: &begun.ChangeID,
		Stage:    "designing",
		Headline: "Checking the reservation and reminder rules before saving the design",
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read your request and confirm the current library rules", Status: "done"},
			{Title: "Check how holds are stored in the catalog and loans services", Status: "done"},
			{Title: "Trace how reservations expire", Status: "in_progress"},
			{Title: "Draft the pickup workflow", Status: "pending"},
			{Title: "Draft the cancellation rules", Status: "pending"},
			{Title: "Compare pickup desk and home branch options", Status: "pending"},
			{Title: "Check the design against your request", Status: "pending"},
			{Title: "Save the final proposal for review", Status: "pending"},
		},
	})
	if err != nil {
		return err
	}
	ws.run.summary = "The original request is readable while the Architect checks the design."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Handle == ws.guideHandle && role.State == "working" && role.Progress != nil
		})
	})
}

// prepareAnswerFlow publishes a design with two open choices and keeps the
// Skeptic at startup while the reader moves its Architect checklist into Design.
func prepareAnswerFlow(ctx context.Context, ws *workspace) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	// Wait for the person's Start in the browser and the checks it
	// authorizes before the Architect asks Highbay to refresh Story. A check
	// that fails ends the scenario with its own message.
	if view.Adoption == nil {
		return errors.New("answer scenario is missing repository readiness")
	}
	switch next := view.Adoption.NextAction; {
	case next == "send_request":
	case slices.Contains(startCheckSteps, next):
		return errAwaitInput
	default:
		return startCheckFailure(view.Adoption)
	}
	// Like a real Architect, open the started request before asking Highbay
	// to check the draft, so while the check runs the reader sees the
	// Architect's card with its current step, not a request still waiting to
	// be opened.
	brief, err := invoke[genhighbay.ArchitectBrief](ctx, ws.guide.GetBrief(), &genhighbay.GetBriefPayload{
		ChangeID: ws.run.changeID,
	})
	if err != nil {
		return err
	}
	// Wait for the browser's Start designing click to authorize design on this commit.
	if brief.NextAction != nil && brief.NextAction.Action.Kind() == genhighbay.BriefNextActionKindStartRequest {
		return errAwaitInput
	}
	draft, err := ws.prepareReservationQuestions(ctx)
	if err != nil {
		return err
	}
	_, err = invoke[genhighbay.ChangeCard](ctx, ws.guide.ProposeChange(), &genhighbay.ProposeChangePayload{
		ChangeID: ws.run.changeID, StoryRefreshOpID: draft.OpID, OutcomesRevision: brief.Revision,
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
	ws.run.summary = "Two open choices while the Skeptic starts."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Role == "skeptic" && role.State == "starting"
		})
	})
}

// reviewAnswerFlow completes the Skeptic's turn before following the Architect
// through evaluation and the application of answers.
func reviewAnswerFlow(ctx context.Context, ws *workspace) error {
	proposal, err := invoke[genhighbay.ChangeCard](ctx, ws.user.GetChange(),
		&genhighbay.GetChangePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	if err := ws.reviewProposal(ctx, proposal.ChangeID, proposal.RequestRevision, true); err != nil {
		return err
	}
	ws.run.summary = "Two open choices on the saved proposal."
	return nil
}

// prepareReservationQuestions evaluates library Story with two open Decisions.
func (ws *workspace) prepareReservationQuestions(ctx context.Context) (*genhighbay.StoryRefresh, error) {
	folder, err := ws.draftFolder(ctx)
	if err != nil {
		return nil, err
	}
	if err := ws.editLibraryDraft(folder); err != nil {
		return nil, err
	}
	service := libraryServices(ws.run.name)[0]
	if err := replaceAvailabilityFlow(folder, service, reservationExpiryFlow(service)); err != nil {
		return nil, err
	}
	return ws.refresh(ctx)
}

// reservationExpiryFlow is service's availability flow as a member checks an
// unclaimed reservation after its pickup deadline. It keeps the flow and step
// keys and the status call of the flow it replaces, and carries the two open
// Decisions, so each question belongs to the flow it governs.
func reservationExpiryFlow(service string) string {
	return fmt.Sprintf(`Flow("%[1]s_flow_2", "Check a reservation after the pickup deadline", func() {
	Decision("hold_window", "How long does the library hold an unclaimed reservation?", func() {
		DraftOption("One full day")
		DraftOption("Three full days")
	})
	Decision("expiry_notice", "Who should receive an expired reservation notice?", func() {
		DraftOption("The library member")
		Option("The pickup desk", func() {
			Commitment("The pickup desk gets a notice when a reservation expires.")
			ChangesContainer("%[1]s", "Notifies the pickup desk when a reservation expires.")
		})
	})
	Trigger("%[1]s_flow_2_request", "%[1]s_member", "The member looks up a reservation nobody picked up", func() { InArea("%[1]s_area"); Calls("%[1]s", "status") })
	Happens("%[1]s_flow_2_shown", "The member sees the hold expired and the book is available again", func() { After("%[1]s_flow_2_request"); InArea("%[1]s_area"); AsOutcome() })
	Example("member_request", "A reservation nobody picked up", func(){
		Input("The member looks up a reservation that was not picked up before its pickup deadline.")
		Expect("The member sees that the hold expired and the book is available to reserve again.")
		Kind("deterministic")
	})
})
`, service)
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
		"# Picking up reservations\n\n## Pickup instructions\n\n"+
			strings.Repeat("Members collect a hold at the pickup desk and confirm the reservation before taking the book. ", 4)+
			"Read the [pickup reference](../pickup-reference.md#hours--holidays) for opening hours and the "+
			"[retry rules](#retries--recovery) before trying again.\n\n"+
			strings.Repeat("The label \\`@all\\` & the pickup date are printed on the reservation slip. ", 4)+
			"\n\n## Retries / recovery\n")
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
	if err := finalizeReservationChoices(work.InputDirectory); err != nil {
		return err
	}
	if err := writeReservationDocument(work.InputDirectory, reservationHoldsPath, reservationHoldsText); err != nil {
		return err
	}
	refresh := &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: work.UpdateID, RequestRevision: work.RequestRevision,
	}
	evaluated, err := invoke[genhighbay.StoryRefresh](ctx, ws.guide.RefreshDesignUpdate(), refresh)
	if err != nil {
		return err
	}
	for evaluated.State == "running" {
		evaluated, err = invoke[genhighbay.StoryRefresh](ctx, ws.guide.RefreshDesignUpdate(), refresh)
		if err != nil {
			return err
		}
	}
	if evaluated.State != "succeeded" {
		return fmt.Errorf("answer update evaluation %s: %s", evaluated.State, textOrEmpty(evaluated.Diagnostic))
	}
	err = reviseReservationProposal(ctx, ws, card, work.RequestRevision, &work.UpdateID,
		evaluated.OpID, "Document the reservation window and who gets a notice.")
	if err == nil {
		ws.run.summary = "The Architect updated the design from both saved answers."
	}
	return err
}

// finalizeReservationChoices gives both selected options concrete commitments
// under the same labels before the Architect publishes their assignment.
func finalizeReservationChoices(folder string) error {
	story := filepath.Join(folder, reservationStoryPath)
	words, err := os.ReadFile(story)
	if err != nil {
		return err
	}
	finalized := string(words)
	for _, replacement := range [][2]string{
		{`DraftOption("One full day")`, "Option(\"One full day\", func() {\n\t\t\t" + holdCommitment + "\n\t\t\tNoStructuralChange()\n\t\t})"},
		{`DraftOption("The library member")`, "Option(\"The library member\", func() {\n\t\t\t" + noticeCommitment + "\n\t\t\tNoStructuralChange()\n\t\t})"},
	} {
		if !strings.Contains(finalized, replacement[0]) {
			return errors.New("the draft does not offer " + replacement[0] + " to finalize")
		}
		finalized = strings.ReplaceAll(finalized, replacement[0], replacement[1])
	}
	return os.WriteFile(story, []byte(finalized), 0o600)
}

// proposeReservationHistory adds a separate open Decision in the next
// revision, leaving the receipt for the two applied choices readable.
func proposeReservationHistory(ctx context.Context, ws *workspace) error {
	folder, err := ws.draftFolder(ctx, reservationStoryPath, reservationHoldsPath)
	if err != nil {
		return err
	}
	document, err := os.ReadFile(filepath.Join(folder, reservationHoldsPath))
	if err != nil {
		return err
	}
	if string(document) != reservationHoldsText {
		return errors.New("the draft did not receive the saved reservation document")
	}
	story := filepath.Join(folder, reservationStoryPath)
	words, err := os.ReadFile(story)
	if err != nil {
		return err
	}
	if !strings.Contains(string(words), holdCommitment) || !strings.Contains(string(words), noticeCommitment) {
		return errors.New("the draft Story did not receive both saved reservation commitments")
	}
	service := libraryServices(ws.run.name)[0]
	trigger := fmt.Sprintf("\tTrigger(\"%s_flow_2_request\"", service)
	if !strings.Contains(string(words), trigger) {
		return errors.New("the reservation expiry flow is missing its lookup trigger")
	}
	question := `	Decision("history_visibility", "Who can see an expired hold in reservation history?", func() {
		DraftOption("Only the library member")
		DraftOption("The member and desk staff")
	})
`
	updated := strings.Replace(string(words), trigger, question+trigger, 1)
	if err := os.WriteFile(story, []byte(updated), 0o600); err != nil {
		return err
	}
	refreshed, err := ws.refresh(ctx)
	if err != nil {
		return err
	}
	card, err := invoke[genhighbay.ChangeCard](ctx, ws.user.GetChange(),
		&genhighbay.GetChangePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	err = reviseReservationProposal(ctx, ws, card, card.RequestRevision, nil,
		refreshed.OpID, "Ask who can see expired holds in reservation history.")
	if err == nil {
		ws.run.summary = "The Architect saved a new question about reservation history."
	}
	return err
}

// prepareReservationDraft evaluates a document edit in the Architect's draft.
func prepareReservationDraft(
	ctx context.Context, ws *workspace, path, words string,
) (*genhighbay.StoryRefresh, error) {
	folder, err := ws.draftFolder(ctx)
	if err != nil {
		return nil, err
	}
	if err := writeReservationDocument(folder, path, words); err != nil {
		return nil, err
	}
	return ws.refresh(ctx)
}

// writeReservationDocument creates or replaces a document in the selected source.
func writeReservationDocument(folder, path, words string) error {
	path = filepath.Join(folder, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(words), 0o600)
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
			Summary:       "Explain how reservation holds expire",
			QuestionEdits: []*genhighbay.AmbiguityEdit{}, Examples: []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds: []string{}, PreservedBehaviors: []string{"Members can still search the catalog."},
		},
	})
	return err
}
