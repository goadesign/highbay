// This file pins how take_design_update names the publishing follow-up for
// every Design update kind, so the Architect never learns it from a refusal.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
)

// TestDesignUpdateApplyWithPerKind pins the code-derived follow-up carried
// by an assignment: every kind refreshes the Story first, except saved
// responses to earlier agreements — a question answer, which revises
// directly unless keeping that answer on a proposal with an evaluated
// design, and an acceptance-example or preserved-behavior response, which
// changes only the Change Card and always revises directly.
func TestDesignUpdateApplyWithPerKind(t *testing.T) {
	designed := storedChangeCard{proposed: &storedRevision{systemEval: &designeval.SystemEvaluation{}}}
	undesigned := storedChangeCard{proposed: &storedRevision{}}
	questionResponse := func(response genhighbay.QuestionAnswerResponse) genhighbay.DesignUpdateEdit {
		return genhighbay.NewDesignUpdateEditResolveQuestionAnswer(
			&genhighbay.DesignUpdateEditBranchResolveQuestionAnswer{
				Previous: &genhighbay.RecordedQuestionAnswer{},
				Response: response,
			})
	}
	exampleResponse := genhighbay.NewDesignUpdateEditResolveExampleReview(
		&genhighbay.DesignUpdateEditBranchResolveExampleReview{
			Previous: &genhighbay.RecordedExample{ExampleID: "ex-1"},
			Response: genhighbay.NewExampleReviewResponseAccept(&genhighbay.AcceptExampleChange{}),
		})
	preservedResponse := genhighbay.NewDesignUpdateEditResolvePreservedReview(
		&genhighbay.DesignUpdateEditBranchResolvePreservedReview{
			Previous: &genhighbay.RecordedPreservedBehavior{Text: "Orders ship within a day."},
			Response: genhighbay.NewPreservedReviewResponseAccept(&genhighbay.AcceptPreservedChange{}),
		})
	for _, tc := range []struct {
		name   string
		record storedChangeCard
		input  genhighbay.DesignUpdateEdit
		want   string
	}{
		{"document edit refreshes first", designed,
			genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{Path: "docs/design/notes.md", Markdown: "# Notes\n"}),
			"refresh_story_then_revise_change"},
		{"answer refreshes first", designed,
			genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{}),
			"refresh_story_then_revise_change"},
		{"removal response refreshes first", designed,
			genhighbay.NewDesignUpdateEditResolveRemoval(&genhighbay.DesignUpdateEditBranchResolveRemoval{}),
			"refresh_story_then_revise_change"},
		{"restore refreshes first", designed,
			genhighbay.NewDesignUpdateEditRestore(&genhighbay.DesignUpdateEditBranchRestore{TargetRevision: "earlier"}),
			"refresh_story_then_revise_change"},
		{"undo refreshes first", designed,
			genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{TargetUpdateID: "applied"}),
			"refresh_story_then_revise_change"},
		{"keeping an earlier answer on a designed proposal refreshes first", designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseKeep(&genhighbay.RetainQuestionAnswer{})),
			"refresh_story_then_revise_change"},
		{"keeping an earlier answer without a design revises directly", undesigned,
			questionResponse(genhighbay.NewQuestionAnswerResponseKeep(&genhighbay.RetainQuestionAnswer{})),
			"revise_change"},
		{"removing an earlier answer revises directly", designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseRemove(&genhighbay.DropAnsweredQuestion{})),
			"revise_change"},
		{"choosing a new answer revises directly even when a design exists", designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: "Nobody"})),
			"revise_change"},
		{"choosing a new answer without a design revises directly", undesigned,
			questionResponse(genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: "Nobody"})),
			"revise_change"},
		{"accepting an edited example revises directly even when a design exists", designed,
			exampleResponse, "revise_change"},
		{"accepting an edited example without a design revises directly", undesigned,
			exampleResponse, "revise_change"},
		{"accepting a dropped preserved behavior revises directly even when a design exists", designed,
			preservedResponse, "revise_change"},
		{"accepting a dropped preserved behavior without a design revises directly", undesigned,
			preservedResponse, "revise_change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := savedDesignUpdate{Item: genhighbay.DesignUpdate{Input: tc.input}}
			got := designUpdateApplyWith(tc.record, update, false)
			assert.Equal(t, tc.want, got)
			drawingReview := designUpdateApplyWith(tc.record, update, true)
			if tc.want == "refresh_story_then_revise_change" {
				assert.Equal(t, "refresh_design_update_then_revise_change", drawingReview)
			} else {
				assert.Equal(t, tc.want, drawingReview)
			}
		})
	}
}

// TestDesignUpdateForRevisionRequiresRefreshedStory pins the refusal side
// of the same predicate: publishing without the succeeded refresh op is
// refused exactly where apply_with names refresh_story_then_revise_change,
// including a choose response on a designed proposal, which revises only
// once the Story has been refreshed.
func TestDesignUpdateForRevisionRequiresRefreshedStory(t *testing.T) {
	designed := &designeval.SystemEvaluation{}
	questionResponse := func(response genhighbay.QuestionAnswerResponse) genhighbay.DesignUpdateEdit {
		return genhighbay.NewDesignUpdateEditResolveQuestionAnswer(
			&genhighbay.DesignUpdateEditBranchResolveQuestionAnswer{
				Previous: &genhighbay.RecordedQuestionAnswer{},
				Response: response,
			})
	}
	applyingRecord := func(eval *designeval.SystemEvaluation, input genhighbay.DesignUpdateEdit) storedChangeCard {
		return storedChangeCard{
			proposed: &storedRevision{
				card:       &genhighbay.ChangeCard{ChangeID: "chg", RequestRevision: "rev"},
				systemEval: eval,
			},
			designUpdates: []savedDesignUpdate{{
				Item: genhighbay.DesignUpdate{
					UpdateID: "update-1", Input: input,
					Status: genhighbay.NewDesignUpdateStateApplying(&genhighbay.DesignUpdateApplying{}),
				},
				AppliedFrom: "rev",
			}},
		}
	}
	revisePayload := func(op *string) *genhighbay.ReviseChangePayload {
		updateID := "update-1"
		return &genhighbay.ReviseChangePayload{
			ChangeID: "chg", RequestRevision: "rev", DesignUpdateID: &updateID, StoryRefreshOpID: op,
		}
	}
	op := "op-1"
	for _, tc := range []struct {
		name   string
		record storedChangeCard
		op     *string
		want   string
	}{
		{"document edit without the refresh op is refused", applyingRecord(designed,
			genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{Path: "docs/design/notes.md", Markdown: "# Notes\n"})), nil, "run refresh_story"},
		{"document edit with the refresh op proceeds", applyingRecord(designed,
			genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{Path: "docs/design/notes.md", Markdown: "# Notes\n"})), &op, ""},
		{"choosing a new answer proceeds without the refresh op", applyingRecord(designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: "Nobody"}))), nil, ""},
		{"choosing a new answer proceeds with the refresh op", applyingRecord(designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: "Nobody"}))), &op, ""},
		{"choosing a new answer without a design proceeds without the refresh op", applyingRecord(nil,
			questionResponse(genhighbay.NewQuestionAnswerResponseChoose(&genhighbay.QuestionAnswerResponseBranchChoose{Answer: "Nobody"}))), nil, ""},
		{"keeping an earlier answer on a designed proposal without the refresh op is refused", applyingRecord(designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseKeep(&genhighbay.RetainQuestionAnswer{}))), nil, "run refresh_story"},
		{"removing an earlier answer on a designed proposal proceeds without the refresh op", applyingRecord(designed,
			questionResponse(genhighbay.NewQuestionAnswerResponseRemove(&genhighbay.DropAnsweredQuestion{}))), nil, ""},
		{"accepting an edited example proceeds without the refresh op", applyingRecord(designed,
			genhighbay.NewDesignUpdateEditResolveExampleReview(
				&genhighbay.DesignUpdateEditBranchResolveExampleReview{
					Previous: &genhighbay.RecordedExample{ExampleID: "ex-1"},
					Response: genhighbay.NewExampleReviewResponseAccept(&genhighbay.AcceptExampleChange{}),
				})), nil, ""},
		{"accepting a dropped preserved behavior proceeds without the refresh op", applyingRecord(designed,
			genhighbay.NewDesignUpdateEditResolvePreservedReview(
				&genhighbay.DesignUpdateEditBranchResolvePreservedReview{
					Previous: &genhighbay.RecordedPreservedBehavior{Text: "Orders ship within a day."},
					Response: genhighbay.NewPreservedReviewResponseAccept(&genhighbay.AcceptPreservedChange{}),
				})), nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update, err := designUpdateForRevision(tc.record, revisePayload(tc.op))
			if tc.want == "" {
				assert.NoError(t, err)
				if assert.NotNil(t, update) {
					assert.Equal(t, "update-1", update.Item.UpdateID)
				}
			} else {
				assert.ErrorContains(t, err, tc.want)
			}
		})
	}
}
