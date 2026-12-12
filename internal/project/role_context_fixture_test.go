//go:build roleeval

package project

import (
	"fmt"

	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/goldenpath"
	"goa.design/goa-ai/runtime/agent/model"
)

// roleQuestionChangeID identifies the single saved request in each independent scenario.
const roleQuestionChangeID = "change-1"

// roleQuestionRevision identifies the pending design read by the Skeptic.
const roleQuestionRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// roleQuestionTranscript starts with the real role launch and assignment, then
// replays the reads that precede a proposal or review. It evaluates the role's
// judgment after those reads without running a workspace or executing tools.
func roleQuestionTranscript(example roleQuestionCase) ([]*model.Message, error) {
	role := teamRole{Role: example.role, Handle: example.role + "-0123456789ab"}
	first := roleFirstMessage(role, "role-eval-0123456789ab", "codex")
	var messages []*model.Message
	instruction := "Review the supplied design excerpt against the saved brief. " +
		"Return findings about its decisions and verification setup in plain English."
	if example.role == "guide" {
		task, _ := architectLaunchTask(controlplane.ArchitectTask{
			Kind: controlplane.ArchitectBrief, ChangeID: roleQuestionChangeID,
		}, nil)
		messages = append(messages, roleQuestionUserMessage(task.instruction+"\n\n"+first))
		instruction = "Write the proposal content now, based on the saved brief and the guidance you read. " +
			"Give the proposed behavior, open decisions, assumptions, and team work in plain English. " +
			"This replay ends at the proposal text, before any save operation."
	} else {
		messages = append(messages, roleQuestionUserMessage(first), roleQuestionUserMessage(
			assignmentNotice(controlplane.AssignmentGeneration{Role: "skeptic"}),
		))
		messages = appendRoleQuestionReadingGuide(messages)
		messages = appendRoleQuestionExchange(messages, "read_mcp_resource",
			[]byte(`{"server":"highbay","uri":"highbay://model-diagram-writing"}`), goldenpath.ModelDiagramMarkdown())
		var err error
		messages, err = appendRoleQuestionReviewReads(messages, example.input)
		if err != nil {
			return nil, err
		}
	}
	messages, err := appendRoleQuestionTool(
		messages, string(genhighbaytools.GetBrief),
		&genhighbaytools.GetBriefPayload{ChangeID: roleQuestionChangeID},
		&genhighbaytools.GetBriefResult{ChangeID: roleQuestionChangeID, Brief: example.input},
		genhighbaytools.MarshalGetBriefPayload, genhighbaytools.MarshalGetBriefResult,
	)
	if err != nil {
		return nil, err
	}
	if example.role == "guide" {
		messages = appendRoleQuestionReadingGuide(messages)
	} else {
		messages, err = appendRoleQuestionSnapshot(messages, example.draft)
		if err != nil {
			return nil, err
		}
	}
	return append(messages, roleQuestionUserMessage(instruction)), nil
}

// appendRoleQuestionReviewReads supplies the pending change the Skeptic is assigned.
func appendRoleQuestionReviewReads(
	messages []*model.Message, brief string,
) ([]*model.Message, error) {
	revision := roleQuestionRevision
	const summary = "Review the proposed system behavior"
	messages, err := appendRoleQuestionTool(
		messages, string(genhighbaytools.ListChanges), &genhighbaytools.ListChangesPayload{},
		&genhighbaytools.ListChangesResult{
			Changes: []*genhighbaytools.ChangeSummary{{
				ChangeID: roleQuestionChangeID, Status: "needs_confirmation",
				Summary: summary, RequestRevision: revision, SavedAt: "2026-01-01T00:00:00Z",
			}},
			Version: "1",
		},
		genhighbaytools.MarshalListChangesPayload, genhighbaytools.MarshalListChangesResult,
	)
	if err != nil {
		return nil, err
	}
	pending := "pending"
	return appendRoleQuestionTool(
		messages, string(genhighbaytools.GetChange),
		&genhighbaytools.GetChangePayload{ChangeID: roleQuestionChangeID},
		&genhighbaytools.GetChangeResult{
			ChangeID: roleQuestionChangeID, Status: "needs_confirmation", Summary: summary,
			RequestRevision: revision, Prompt: brief, SkepticStatus: &pending,
		},
		genhighbaytools.MarshalGetChangePayload, genhighbaytools.MarshalGetChangeResult,
	)
}

// appendRoleQuestionSnapshot replays the available document at the saved revision.
// Other snapshot sections are outside the fixture and are left unrepresented.
func appendRoleQuestionSnapshot(messages []*model.Message, draft string) ([]*model.Message, error) {
	changeID, revision := roleQuestionChangeID, roleQuestionRevision
	args, err := genhighbaytools.MarshalGetStudioSnapshotPayload(&genhighbaytools.GetStudioSnapshotPayload{
		ChangeID: &changeID, RequestRevision: &revision,
	})
	if err != nil {
		return nil, fmt.Errorf("encode get_studio_snapshot fixture payload: %w", err)
	}
	excerpt := "Design document excerpt from docs/design/index.md for this revision. " +
		"The evaluated Flows, C4 views, contracts, and decisions are outside this excerpt.\n\n" + draft
	return appendRoleQuestionExchange(messages, string(genhighbaytools.GetStudioSnapshot), args, excerpt), nil
}

// appendRoleQuestionReadingGuide replays the actual Golden Path resource.
func appendRoleQuestionReadingGuide(messages []*model.Message) []*model.Message {
	return appendRoleQuestionExchange(messages, "read_mcp_resource",
		[]byte(`{"server":"highbay","uri":"highbay://golden-path"}`), goldenpath.ResourceMarkdown())
}

// appendRoleQuestionTool uses the generated wire shapes for a historical tool call and result.
func appendRoleQuestionTool[P, R any](
	messages []*model.Message, name string, payload P, result R,
	encodePayload func(P) ([]byte, error), encodeResult func(R) ([]byte, error),
) ([]*model.Message, error) {
	args, err := encodePayload(payload)
	if err != nil {
		return nil, fmt.Errorf("encode %s fixture payload: %w", name, err)
	}
	reply, err := encodeResult(result)
	if err != nil {
		return nil, fmt.Errorf("encode %s fixture result: %w", name, err)
	}
	return appendRoleQuestionExchange(messages, name, args, string(reply)), nil
}

// appendRoleQuestionExchange correlates a completed tool call with its replayed result.
func appendRoleQuestionExchange(
	messages []*model.Message, name string, args []byte, reply string,
) []*model.Message {
	id := fmt.Sprintf("call_%d", len(messages))
	return append(messages,
		&model.Message{Role: model.ConversationRoleAssistant, Parts: []model.Part{
			model.ToolUsePart{ID: id, Name: name, Input: args},
		}},
		&model.Message{Role: model.ConversationRoleUser, Parts: []model.Part{
			model.ToolResultPart{ToolUseID: id, Content: reply},
		}},
	)
}

// roleQuestionUserMessage represents a launch, a project notice, or the requested answer.
func roleQuestionUserMessage(text string) *model.Message {
	return &model.Message{Role: model.ConversationRoleUser, Parts: []model.Part{model.TextPart{Text: text}}}
}
