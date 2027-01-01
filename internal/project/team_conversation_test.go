// These tests cover the conversation between the user and the team: what the
// page reads from Chorus and what a posted message becomes.
package project

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	genchorusclient "github.com/goadesign/chorus/gen/http/view/client"
	genchorusserver "github.com/goadesign/chorus/gen/http/view/server"
	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// observeChorus gives the server's observation the stand-in's current swarm,
// as the supervisor's next read would.
func observeChorus(t *testing.T, server *Server, fakes *teamFakes) {
	t.Helper()
	record, _ := server.currentTeam()
	view, err := fakes.chorus.View(t.Context(), &genchorus.ViewPayload{Swarm: record.Team})
	require.NoError(t, err)
	server.team.observed.chorusRead(view, true)
}

// TestMessageText checks the text Chorus stores for each recipient and each
// kind of page context.
func TestMessageText(t *testing.T) {
	answerInstructions := "Read my exact answers with get_change before revising the proposal." +
		" Edit these saved questions by ID in question_edits, include my exact answer in the options, set its draft_option to it," +
		" change the design, Story, examples and preserved behaviors to match, and submit the revision with revise_change," +
		" which is refused until it implements every answer above."
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	skeptic := teamRole{Role: "skeptic", Handle: "skeptic-1"}
	roles := []teamRole{guide, {Role: "builder", Handle: "builder-1"}}
	change, flow := "refunds", "over-limit"
	for _, test := range []struct {
		name    string
		payload genhighbay.SendTeamMessagePayload
		// answers are the answers the control plane recorded for a
		// revise_answers context, nil for every other message.
		answers []controlplane.RequestedAnswer
		want    string
	}{
		{name: "a plain team message", payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "Status?"}, want: "@guide-1 Status?"},
		{name: "the guide", payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Build refunds"}, want: "@guide-1 Build refunds"},
		{name: "the skeptic", payload: genhighbay.SendTeamMessagePayload{To: "skeptic", Text: "Check deploy confirmation"}, want: "@skeptic-1 Check deploy confirmation"},
		{name: "a worker", payload: genhighbay.SendTeamMessagePayload{To: "builder", Text: "Why two commits?"}, want: "@builder-1 Why two commits?"},
		{
			name: "free-form refinement of an existing Change Card",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Support CSV output too.", Context: genhighbay.NewTeamMessageSubjectRefineChange(
				&genhighbay.ChangeRevisionRef{ChangeID: "refunds", RequestRevision: "rev-3"},
			)},
			want: "@guide-1 Support CSV output too.\n\n**Revise this Change Card** (change `refunds`, latest request revision `rev-3`): Update the draft for this request and submit a revised Change Card with revise_change.",
		},
		{
			// Only answers the draft lacks name the question ID for revision.
			name: "answers the draft must implement beside answers it already implements",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Revise the draft.", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-2", Answers: map[string]string{"q3": "Nobody", "q2": "Manager approves", "q1": "Total charged"}},
			)},
			answers: []controlplane.RequestedAnswer{
				{QuestionID: "q1", Question: "What does the limit count?", Answer: "Total charged", Option: true},
				{Question: "Who approves above the limit?", Answer: "Manager approves", Option: true, Implemented: true},
				{QuestionID: "q3", Question: "Who is told?", Answer: "Nobody", Option: true},
			},
			want: "@guide-1 Revise the draft.\n\n**Revise the draft to implement my answers** (change `refunds`, request revision `rev-2`):" +
				"\n\nQuestion `q1`:\n\n> What does the limit count?  \n> → Total charged" +
				"\n\nQuestion `q3`:\n\n> Who is told?  \n> → Nobody\n\n" + answerInstructions +
				"\n\nThe draft already implements these answers; keep accepting them:\n\n> Who approves above the limit?  \n> → Manager approves",
		},
		{
			// The Architect wrote the question and the option, so the
			// broadcast in them is quoted as text.
			name: "a chosen option",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "I chose this option.", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "holds", RequestRevision: "rev-4", Answers: map[string]string{"q1": "Email @all waitlisted patrons."}},
			)},
			answers: []controlplane.RequestedAnswer{{
				QuestionID: "q1", Question: "Should we notify @all members when a hold expires?", Answer: "Email @all waitlisted patrons.",
				Option: true,
			}},
			want: "@guide-1 I chose this option.\n\n**Revise the draft to implement my answers** (change `holds`, request revision `rev-4`):" +
				"\n\nQuestion `q1`:\n\n> Should we notify &#64;all members when a hold expires?  \n> → Email &#64;all waitlisted patrons\\.\n\n" +
				answerInstructions,
		},
		{
			// The person's words are the message text, so the post does not
			// repeat them.
			name: "an answer in the person's own words",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Count refunds too. ", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-2", Answers: map[string]string{"q1": "Count refunds too. "}},
			)},
			answers: []controlplane.RequestedAnswer{{QuestionID: "q1", Question: "What does the limit count?", Answer: "Count refunds too."}},
			want: "@guide-1 Count refunds too. \n\n**Revise the draft to implement my answers** (change `refunds`, request revision `rev-2`):" +
				"\n\nQuestion `q1`, answered by my message above:\n\n> What does the limit count?\n\n" + answerInstructions,
		},
		{
			// Typed answers other than the message text are the person's
			// words too: each is quoted under its question, and a mention in
			// one notifies nobody.
			name: "answers in the person's own words beside a different message",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Please revise", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-2", Answers: map[string]string{"q1": "Refund @all members", "q2": "Ask the manager first"}},
			)},
			answers: []controlplane.RequestedAnswer{
				{QuestionID: "q1", Question: "Who gets the refund?", Answer: "Refund @all members"},
				{QuestionID: "q2", Question: "Who approves?", Answer: "Ask the manager first"},
			},
			want: "@guide-1 Please revise\n\n**Revise the draft to implement my answers** (change `refunds`, request revision `rev-2`):" +
				"\n\nQuestion `q1`, answered in my own words:\n\n> Who gets the refund?  \n> → Refund &#64;all members" +
				"\n\nQuestion `q2`, answered in my own words:\n\n> Who approves?  \n> → Ask the manager first\n\n" + answerInstructions,
		},
		{
			// Only the answer equal to the message points to it; the other
			// keeps its own words under its own question.
			name: "an answer equal to the message beside another typed answer",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Count refunds too.", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-2", Answers: map[string]string{"q1": "Count refunds too.", "q2": "Ask the manager first"}},
			)},
			answers: []controlplane.RequestedAnswer{
				{QuestionID: "q1", Question: "What does the limit count?", Answer: "Count refunds too."},
				{QuestionID: "q2", Question: "Who approves?", Answer: "Ask the manager first"},
			},
			want: "@guide-1 Count refunds too.\n\n**Revise the draft to implement my answers** (change `refunds`, request revision `rev-2`):" +
				"\n\nQuestion `q1`, answered by my message above:\n\n> What does the limit count?" +
				"\n\nQuestion `q2`, answered in my own words:\n\n> Who approves?  \n> → Ask the manager first\n\n" + answerInstructions,
		},
		{
			name: "answers taken back to what the draft implements",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Keep the plan.", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-2", Answers: map[string]string{"q1": "Total charged"}},
			)},
			answers: []controlplane.RequestedAnswer{{Question: "What does the limit count?", Answer: "Total charged", Option: true, Implemented: true}},
			want: "@guide-1 Keep the plan.\n\n**My answers are now what the draft already implements** (change `refunds`, request revision `rev-2`):" +
				" no revision is needed for them, an earlier request to change them no longer applies, and a revision that stops accepting them is refused." +
				"\n\n> What does the limit count?  \n> → Total charged",
		},
		{
			name: "an architecture element of a change",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Why a queue?", Context: genhighbay.NewTeamMessageSubjectArchitectureElement(
				&genhighbay.ArchitectureElementRef{ChangeID: &change, ElementID: "refunds.queue", ElementName: "Refund queue"},
			)},
			want: "@guide-1 Why a queue?\n\n**About this architecture element:** Refund queue (`refunds.queue`), change `refunds`",
		},
		{
			name: "an architecture element without a change",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Why a queue?", Context: genhighbay.NewTeamMessageSubjectArchitectureElement(
				&genhighbay.ArchitectureElementRef{ElementID: "refunds.queue", ElementName: "Refund queue"},
			)},
			want: "@guide-1 Why a queue?\n\n**About this architecture element:** Refund queue (`refunds.queue`)",
		},
		{
			name: "a Story flow",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Split this.", Context: genhighbay.NewTeamMessageSubjectStoryFlow(
				&genhighbay.StoryFlowRef{ChangeID: &change, Story: "Refunds", FlowKey: &flow},
			)},
			want: "@guide-1 Split this.\n\n**About this Story:** Refunds, flow `over-limit`, change `refunds`",
		},
		{
			name: "a whole Story",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Split this.", Context: genhighbay.NewTeamMessageSubjectStoryFlow(
				&genhighbay.StoryFlowRef{Story: "Refunds"},
			)},
			want: "@guide-1 Split this.\n\n**About this Story:** Refunds",
		},
		{
			name: "an architecture element sent to builder",
			payload: genhighbay.SendTeamMessagePayload{To: "builder", Text: "Check retry policy here.", Context: genhighbay.NewTeamMessageSubjectArchitectureElement(
				&genhighbay.ArchitectureElementRef{ChangeID: &change, ElementID: "refunds.queue", ElementName: "Refund queue"},
			)},
			want: "@builder-1 Check retry policy here.\n\n**About this architecture element:** Refund queue (`refunds.queue`), change `refunds`",
		},
		{
			name: "a Story flow sent to team",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "Edge case note.", Context: genhighbay.NewTeamMessageSubjectStoryFlow(
				&genhighbay.StoryFlowRef{ChangeID: &change, Story: "Refunds", FlowKey: &flow},
			)},
			want: "@guide-1 Edge case note.\n\n**About this Story:** Refunds, flow `over-limit`, change `refunds`",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, _, err := messageText(&test.payload, guide, skeptic, roles, "", false, test.answers, nil)
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}

	for _, test := range []struct {
		name    string
		payload genhighbay.SendTeamMessagePayload
		want    string
	}{
		{name: "a worker no build has registered", payload: genhighbay.SendTeamMessagePayload{To: "test_writer", Text: "Hello"}, want: "not part of this project's team yet"},
		{
			name: "refine_change context sent to builder",
			payload: genhighbay.SendTeamMessagePayload{To: "builder", Text: "Revise card", Context: genhighbay.NewTeamMessageSubjectRefineChange(
				&genhighbay.ChangeRevisionRef{ChangeID: "refunds", RequestRevision: "rev-1"},
			)},
			want: "Send change authoring messages to the Architect.",
		},
		{
			name: "revise_answers context sent to builder",
			payload: genhighbay.SendTeamMessagePayload{To: "builder", Text: "Revise answers", Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
				&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-1", Answers: map[string]string{"q1": "A"}},
			)},
			want: "Send change authoring messages to the Architect.",
		},
		{
			name: "service_key sent before multi-service build workers are registered",
			payload: func() genhighbay.SendTeamMessagePayload {
				svc := "correlator"
				return genhighbay.SendTeamMessagePayload{To: "builder", ServiceKey: &svc, Text: "Fix slice"}
			}(),
			want: "not part of this project's team yet",
		},
		{
			name:    "one character past the ordinary conversation limit",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: strings.Repeat("a", chorusTextLimit+1)},
			want:    "too long",
		},
		{
			name:    "one multi-byte character past the ordinary conversation limit",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: strings.Repeat("é", chorusTextLimit+1)},
			want:    "too long",
		},
		{
			name:    "a mention that takes the text past the ordinary conversation limit",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: strings.Repeat("a", chorusTextLimit)},
			want:    "too long",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := messageText(&test.payload, guide, skeptic, roles, "", false, nil, nil)
			assert.Equal(t, "unprocessable", errorName(err))
			assert.ErrorContains(t, err, test.want)
		})
	}

	// Chorus counts characters, not bytes: a message of multi-byte
	// characters is as long as one of single-byte characters.
	for _, character := range []string{"a", "é", "語"} {
		t.Run("exactly the ordinary conversation limit, of "+character, func(t *testing.T) {
			prefix := "@" + guide.Handle + " "
			body := strings.Repeat(character, chorusTextLimit-len(prefix))
			got, _, err := messageText(&genhighbay.SendTeamMessagePayload{To: "team", Text: body}, guide, skeptic, roles, "", false, nil, nil)
			require.NoError(t, err)
			assert.Equal(t, prefix+body, got)
		})
	}
}

// TestMessageContextIsLiteral keeps the supplied label and identifiers out of
// the stored post's mention syntax, while the person's text can address roles.
func TestMessageContextIsLiteral(t *testing.T) {
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	skeptic := teamRole{Role: "skeptic", Handle: "skeptic-1"}
	builder := teamRole{Role: "builder", Handle: "builder-1", ServiceKey: "Orders @reviewer"}
	roles := []teamRole{guide, skeptic, builder}
	for _, test := range []struct {
		name, to string
		context  genhighbay.TeamMessageSubject
		want     string
	}{
		{
			name: "architecture", to: "guide",
			context: genhighbay.NewTeamMessageSubjectArchitectureElement(&genhighbay.ArchitectureElementRef{
				ElementID: "queue` @reviewer\n    next", ElementName: "Queue `@reviewer` & records", ChangeID: new("@reviewer"),
			}),
			want: "Queue \\`&#64;reviewer\\` &amp; records (queue\\` &#64;reviewer  \n&#32;&#32;&#32;&#32;next), change &#64;reviewer",
		},
		{
			name: "story", to: "guide",
			context: genhighbay.NewTeamMessageSubjectStoryFlow(&genhighbay.StoryFlowRef{
				Story: "Notify @reviewer\n1) Keep this line", FlowKey: new("@reviewer"), ChangeID: new("@reviewer"),
			}),
			want: "Notify &#64;reviewer  \n1\\) Keep this line, flow &#64;reviewer, change &#64;reviewer",
		},
		{
			name: "revision", to: "guide",
			context: genhighbay.NewTeamMessageSubjectRefineChange(&genhighbay.ChangeRevisionRef{
				ChangeID: "@reviewer", RequestRevision: "@reviewer",
			}),
			want: "(change &#64;reviewer, latest request revision &#64;reviewer)",
		},
		{
			name: "trial", to: "builder",
			context: genhighbay.NewTeamMessageSubjectLiveTarget(&genhighbay.LiveTargetTrialRef{
				CandidateCommit: strings.Repeat("a", 40), ServiceKey: &builder.ServiceKey,
			}),
			want: "service Orders &#64;reviewer.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := &genhighbay.SendTeamMessagePayload{To: test.to, Text: "@Skeptic Take a look.", Context: test.context}
			if test.to == "builder" {
				payload.ServiceKey = &builder.ServiceKey
			}
			got, _, err := messageText(payload, guide, skeptic, roles, "", false, nil, nil)
			require.NoError(t, err)
			assert.Contains(t, got, "@skeptic-1 Take a look.")
			assert.NotContains(t, got, "@reviewer")
			assert.Contains(t, got, test.want)
		})
	}
}

// TestDesignNoteMessage checks the complete note against the
// pinned Chorus decoder and proves which mentions can wake a role.
func TestDesignNoteMessage(t *testing.T) {
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	skeptic := teamRole{Role: "skeptic", Handle: "skeptic-1"}
	roles := []teamRole{guide, skeptic}
	const reference = "Design in view: /views?revision=saved&flow=notify\nAssumption on step: send-note"
	const quotation = "Copy `@all` & @Skeptic exactly.\n\n    \tWait for confirmation."
	const footer = "\n\nDesign reference:\n\n> " +
		`Design in view\: /views?revision\=saved&amp;flow\=notify` + "  \n> " +
		`Assumption on step\: send\-note` + "  \n> " +
		"Copy \\`&#64;all\\` &amp; &#64;Skeptic exactly\\.  \n>   \n> &#32;&#32;&#32;&#32;&#9;Wait for confirmation\\."
	// Only the person-authored mention becomes a routing mention.
	designNote := &genhighbay.DesignNoteReference{Reference: reference, Quotation: quotation}
	payload := genhighbay.SendTeamMessagePayload{
		To: "guide", Text: "@Skeptic Check this assumption.",
		Context: genhighbay.NewTeamMessageSubjectDesignNote(designNote),
	}
	got, mentions, err := messageText(&payload, guide, skeptic, roles, "", false, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "@guide-1 @skeptic-1 Check this assumption."+footer, got)
	assert.ElementsMatch(t, []string{guide.Handle, skeptic.Handle}, mentions)

	// A fixed-width byte count would refuse this valid multi-byte message.
	// Include the prefix, footer and at-sign escaping in the boundary check.
	payload.Text = strings.Repeat("é", 3000)
	want := "@guide-1 " + payload.Text + footer
	extra := strings.Repeat("語", 16000-utf8.RuneCountInString(want))
	designNote.Quotation += extra
	got, mentions, err = messageText(&payload, guide, skeptic, roles, "", false, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, want+extra, got)
	assert.Equal(t, []string{guide.Handle}, mentions)
	post := &genchorusserver.PostMessageRequestBody{
		Sender: new("you-1"), Kind: new("human"), To: new("#design"), Text: &got,
	}
	require.NoError(t, genchorusserver.ValidatePostMessageRequestBody(post))

	designNote.Quotation += "語"
	over := got + "語"
	post.Text = &over
	require.Error(t, genchorusserver.ValidatePostMessageRequestBody(post))
	_, _, err = messageText(&payload, guide, skeptic, roles, "", false, nil, nil)
	assert.Equal(t, "unprocessable", errorName(err))
	assert.ErrorContains(t, err, "message and its design reference are too long")
	assert.ErrorContains(t, err, "copy it before selecting a shorter passage")
}

// TestAnswersMessageLimit checks a post of answers against the pinned Chorus
// decoder. The questions it quotes are the Architect's words, so the post may
// fill a Chorus message, and a longer one is refused with a recovery that
// does not ask the person to shorten words they did not write.
func TestAnswersMessageLimit(t *testing.T) {
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	skeptic := teamRole{Role: "skeptic", Handle: "skeptic-1"}
	send := func(text string, answers ...controlplane.RequestedAnswer) (string, error) {
		chosen := make(map[string]string, len(answers))
		for _, answer := range answers {
			chosen[answer.QuestionID] = answer.Answer
		}
		payload := genhighbay.SendTeamMessagePayload{To: "guide", Text: text, Context: genhighbay.NewTeamMessageSubjectReviseAnswers(
			&genhighbay.DraftAmbiguityAnswers{ChangeID: "refunds", RequestRevision: "rev-2", Answers: chosen},
		)}
		got, _, err := messageText(&payload, guide, skeptic, []teamRole{guide}, "", false, answers, nil)
		return got, err
	}

	// Quoting escapes each backtick, dot, dash, bracket and colon, so this
	// 3,500-character question, which fit in an ordinary 4,000-character
	// message before questions were quoted, now takes more.
	question := strings.Repeat("Use `refund.limit` - e.g. 500.00 - or [store.max]: which one? ", 57)[:3500]
	choice := controlplane.RequestedAnswer{QuestionID: "q1", Question: question, Answer: "Use refund.limit", Option: true}
	got, err := send("I chose this option.", choice)
	require.NoError(t, err)
	assert.Greater(t, utf8.RuneCountInString(got), chorusTextLimit)

	// A post that fills a Chorus message is accepted, and Chorus refuses
	// one character more.
	choice.Question += strings.Repeat("語", chorusPostLimit-utf8.RuneCountInString(got))
	got, err = send("I chose this option.", choice)
	require.NoError(t, err)
	assert.Equal(t, chorusPostLimit, utf8.RuneCountInString(got))
	post := &genchorusserver.PostMessageRequestBody{
		Sender: new("you-1"), Kind: new("human"), To: new("#design"), Text: &got,
	}
	require.NoError(t, genchorusserver.ValidatePostMessageRequestBody(post))
	over := got + "語"
	post.Text = &over
	require.Error(t, genchorusserver.ValidatePostMessageRequestBody(post))

	// Highbay refuses that post before sending it, and names who can
	// shorten the question.
	choice.Question += "語"
	_, err = send("I chose this option.", choice)
	assert.Equal(t, "unprocessable", errorName(err))
	assert.ErrorContains(t, err, "This question is too long to quote with your answer in one Project channel message")
	assert.ErrorContains(t, err, "Ask the Architect to shorten it, then send your answer again.")

	// Several answers can also be sent one at a time.
	second := controlplane.RequestedAnswer{QuestionID: "q2", Question: "Who approves?", Answer: "Ask the manager first"}
	_, err = send("Please revise", choice, second)
	assert.Equal(t, "unprocessable", errorName(err))
	assert.ErrorContains(t, err, "Send the answers one at a time, or ask the Architect to shorten the questions.")
}

// TestMessageTextResolvesRoleMentions follows a user's role names through the
// registered handles and the service currently assigned to each Builder.
func TestMessageTextResolvesRoleMentions(t *testing.T) {
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	skeptic := teamRole{Role: "skeptic", Handle: "skeptic-1"}
	tester := teamRole{Role: "test_writer", Handle: "tests-1"}
	billing := teamRole{Role: "builder", Handle: "builder-1", ServiceKey: "billing-v2"}
	shipping := teamRole{Role: "builder", Handle: "builder-2", ServiceKey: "shipping"}
	repair := teamRole{Role: "test_repair", Handle: "repair-0123456789abcdef12345678"}
	cleanup := teamRole{Role: "legacy_cleanup", Handle: "cleanup-0123456789abcdef12345678"}
	billingKey := billing.ServiceKey
	for _, test := range []struct {
		name      string
		payload   genhighbay.SendTeamMessagePayload
		roles     []teamRole
		want      string
		wantError string
	}{
		{
			name:    "friendly names use the current handles",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@Architect, @guide, @Skeptic and @TESTER @test_writer"},
			roles:   []teamRole{tester},
			want:    "@guide-1, @guide-1, @skeptic-1 and @tests-1 @tests-1",
		},
		{
			name:    "one builder",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@Builder check this"},
			roles:   []teamRole{billing},
			want:    "@builder-1 check this",
		},
		{
			name:    "builders by service key",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@Builder(BILLING-v2), @builder-shipping; @Builder · billing-v2"},
			roles:   []teamRole{billing, shipping},
			want:    "@builder-1, @builder-2; @builder-1",
		},
		{
			name:    "direct target already in the message",
			payload: genhighbay.SendTeamMessagePayload{To: "builder", ServiceKey: &billingKey, Text: "Status, @Builder(billing-v2)?"},
			roles:   []teamRole{billing, shipping},
			want:    "Status, @builder-1?",
		},
		{
			name:    "existing handles, broadcast and unrelated text are preserved",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@all @Builder-1 @external me@builder.dev mid@Architect café@Architect"},
			roles:   []teamRole{billing, shipping},
			want:    "@all @Builder-1 @external me@builder.dev mid@Architect café@Architect",
		},
		{
			name:    "unrelated prose and explicitly entered handles are kept",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@all @external @Test repairing @Legacy cleanups café@Test repair café@Tester"},
			roles:   []teamRole{billing, shipping},
			want:    "@all @external @Test repairing @Legacy cleanups café@Test repair café@Tester",
		},
		{
			name:      "unregistered tester refuses the message",
			payload:   genhighbay.SendTeamMessagePayload{To: "team", Text: "@Tester status?"},
			roles:     []teamRole{billing},
			wantError: "Tester mention needs one registered worker",
		},
		{
			name:    "ambiguous tester refuses the message",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@test_writer status?"},
			roles: []teamRole{
				tester, {Role: "test_writer", Handle: "tests-2"},
			},
			wantError: "Tester mention needs one registered worker",
		},
		{
			name:      "unknown hyphenated builder service refuses the message",
			payload:   genhighbay.SendTeamMessagePayload{To: "team", Text: "@Builder-removed-service status?"},
			roles:     []teamRole{billing, shipping},
			wantError: "Builder mention needs one registered worker",
		},
		{
			name:    "repository worker names keep the selected recipient and other mentions",
			payload: genhighbay.SendTeamMessagePayload{To: "skeptic", Text: "Ask @Test repair and @Legacy cleanup about @Builder · billing-v2."},
			roles:   []teamRole{repair, cleanup, billing, shipping},
			want:    "@skeptic-1 Ask @" + repair.Handle + " and @" + cleanup.Handle + " about @builder-1.",
		},
		{
			name: "an exact repair handle retains its spelling",
			payload: genhighbay.SendTeamMessagePayload{
				To: "team", Text: "@" + strings.ToUpper(repair.Handle) + " status?",
			},
			roles: []teamRole{repair},
			want:  "@" + strings.ToUpper(repair.Handle) + " status?",
		},
		{
			name:      "unregistered test repair refuses the message",
			payload:   genhighbay.SendTeamMessagePayload{To: "team", Text: "@Test repair status?"},
			roles:     []teamRole{cleanup},
			wantError: "Test repair mention needs one registered worker",
		},
		{
			name:    "ambiguous cleanup refuses the message",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "@Legacy cleanup status?"},
			roles: []teamRole{
				cleanup, {Role: "legacy_cleanup", Handle: "cleanup-abcdef0123456789abcdef01"},
			},
			wantError: "Legacy cleanup mention needs one registered worker",
		},
		{
			name:      "unscoped builder requires one registered worker",
			payload:   genhighbay.SendTeamMessagePayload{To: "team", Text: "@Builder status?"},
			roles:     []teamRole{billing, shipping},
			wantError: "Builder mention needs one registered worker",
		},
		{
			name:      "unknown builder service refuses the message",
			payload:   genhighbay.SendTeamMessagePayload{To: "team", Text: "@Builder · removed-service status?"},
			roles:     []teamRole{billing, shipping},
			wantError: "Builder mention needs one registered worker",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, _, err := messageText(&test.payload, guide, skeptic, test.roles, "", false, nil, nil)
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

// TestSendMessage follows the user's first message from the page: nobody
// would answer it, so Highbay starts the guide, then posts the message under
// the user's own handle with a mention that wakes the guide.
func TestSendMessage(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	reply := 4
	message, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "guide", Text: "Build a refund assistant", ReplyTo: &reply,
		GuideChoice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"},
	}, nil)
	require.NoError(t, err)

	guide := teamName("guide", record.ID)
	require.Len(t, fakes.core.runs, 1, "the guide is started for the message")
	assert.Equal(t, "/bin/codex", fakes.core.runs[0].Argv[0], "with the coding agent the user chose")
	assert.Equal(t, "guide", fakes.core.runs[0].Labels[labelRole])
	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	title := "You"
	assert.Equal(t, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: teamName("you", record.ID), Kind: "human", Role: &title,
		To: "#" + record.Team, Text: "@" + guide + " Build a refund assistant", ReplyTo: &reply,
	}, posts[0])
	kind := "human"
	assert.Equal(t, &genhighbay.TeamMessage{
		ID: "#" + record.Team + ":1", Target: "#" + record.Team, Seq: 1, Sender: teamName("you", record.ID), SenderRole: "you",
		Model: &kind, Text: "@" + guide + " Build a refund assistant",
		Mentions:  []*genhighbay.TeamMessageMention{{Handle: guide, Role: "guide"}},
		ReplyTo:   &reply,
		Recipient: genhighbay.NewMessageRecipientOne(genhighbay.MessageRecipientBranchOne(guide)),
		SentAtMs:  message.SentAtMs,
	}, message)

	_, err = registerTestAgent(server, "builder-1", "builder", t.TempDir())
	require.NoError(t, err)
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{To: "team", Text: "Thanks"}, nil)
	require.NoError(t, err)
	assert.Len(t, fakes.core.runs, 1, "a running guide is not started again")
	posts = fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Equal(t, "@"+guide+" Thanks", posts[1].Text)
}

// TestSendMessageStartsTheGuideOnlyWhenNobodyAnswers covers who would answer
// a message for the guide or the team.
func TestSendMessageStartsTheGuideOnlyWhenNobodyAnswers(t *testing.T) {
	for _, test := range []struct {
		name    string
		to      string
		arrange func(t *testing.T, server *Server, fakes *teamFakes)
		starts  int
	}{
		{name: "no guide yet", to: "guide", arrange: func(*testing.T, *Server, *teamFakes) {}, starts: 1},
		{name: "no guide yet, message for the team", to: "team", arrange: func(*testing.T, *Server, *teamFakes) {}, starts: 1},
		{
			name: "a guide session in the user's editor is present in Chorus",
			to:   "guide",
			arrange: func(t *testing.T, server *Server, fakes *teamFakes) {
				handle := teamName("guide", server.state.Record.ID)
				fakes.chorus.set(func(view *genchorus.SwarmView) {
					view.Agents = []*genchorus.Agent{{Handle: handle, WatchingOnThisServer: true}}
				})
				observeChorus(t, server, fakes)
			},
		},
		{
			name: "the guide's terminal ended",
			to:   "guide",
			arrange: func(_ *testing.T, server *Server, fakes *teamFakes) {
				fakes.core.add(hc.Terminal{Address: "old", State: hc.StateFinished, Labels: map[string]string{
					labelProject: server.state.Record.ID, labelRole: "guide", labelManaged: "true",
				}})
			},
			starts: 1,
		},
		{
			name: "a message for a worker starts no guide",
			to:   "builder",
			arrange: func(t *testing.T, server *Server, _ *teamFakes) {
				_, err := registerTestAgent(server, "builder-1", "builder", t.TempDir())
				require.NoError(t, err)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			test.arrange(t, server, fakes)
			_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{To: test.to, Text: "Hello"}, nil)
			require.NoError(t, err)
			assert.Len(t, fakes.core.runs, test.starts)
			assert.Len(t, fakes.chorus.posted(), 1)
		})
	}
}

// TestSendMessageStartsMentionedSkeptic posts a team-channel mention as the
// registered Skeptic handle and starts that role only once across sends.
func TestSendMessageStartsMentionedSkeptic(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	payload := &genhighbay.SendTeamMessagePayload{To: "team", Text: "@Skeptic review this rule"}
	for range 2 {
		message, err := server.SendMessage(userContext(server.state), payload, nil)
		require.NoError(t, err)
		assert.Equal(t, "@"+teamName("skeptic", record.ID)+" review this rule", message.Text)
	}
	require.Equal(t, 1, len(fakes.core.runs))
	assert.Equal(t, "skeptic", fakes.core.runs[0].Labels[labelRole])
}

// TestSendMessageRoutesRepositoryMention checks that the posted handle and the
// returned delivery recipient agree when the person uses a readable worker name.
func TestSendMessageRoutesRepositoryMention(t *testing.T) {
	server, fakes := teamServer(t)
	worker, err := registerTestAgent(server, "repair-1", "test_repair", t.TempDir())
	require.NoError(t, err)
	ctx := userContext(server.state)

	message, err := server.SendMessage(ctx, &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "@Test repair please check the candidate",
	}, nil)
	require.NoError(t, err)
	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Equal(t, "@"+worker.ActorID+" please check the candidate", posts[0].Text)
	assert.Equal(t, genhighbay.NewMessageRecipientOne(genhighbay.MessageRecipientBranchOne(worker.ActorID)), message.Recipient)

	_, err = server.SendMessage(ctx, &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "@Legacy cleanup please check the candidate",
	}, nil)
	assert.Equal(t, "unprocessable", errorName(err))
	assert.Len(t, fakes.chorus.posted(), 1, "a missing worker leaves the channel unchanged")
	assert.Empty(t, fakes.core.runs, "neither message starts the Architect")
}

// TestSendMessageBroadcastStartsAvailableDesignRoles broadcasts to the team
// and starts an existing Skeptic only after Highbay confirms its terminal ended.
func TestSendMessageBroadcastStartsAvailableDesignRoles(t *testing.T) {
	for _, test := range []struct {
		name       string
		registered bool
		stopped    bool
	}{
		{name: "fresh team"},
		{name: "registered with unresolved delivery", registered: true},
		{name: "confirmed stopped Skeptic", registered: true, stopped: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			want := []string{"guide"}
			if test.registered {
				skeptic := teamName("skeptic", server.state.Record.ID)
				_, err := registerTestAgent(server, skeptic, "skeptic", server.state.SkepticDir())
				require.NoError(t, err)
				if test.stopped {
					observeStoppedSkeptic(t, server, skeptic)
					want = append(want, "skeptic")
				}
			}
			message, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
				To: "team", Text: "@all please read this",
			}, nil)
			require.NoError(t, err)
			assert.Equal(t, "@all please read this", message.Text)
			var started []string
			for _, run := range fakes.core.runs {
				started = append(started, run.Labels[labelRole])
			}
			assert.Equal(t, want, started)
		})
	}
}

// TestSendMessageQuotesSavedAnswers posts answers in Project channel for the
// Architect. A broadcast in the Architect's question or option notifies
// nobody and starts no role, while a mention in the person's own words does.
func TestSendMessageQuotesSavedAnswers(t *testing.T) {
	question := "Should we notify @all members when a hold expires?"
	for _, test := range []struct {
		name, text, answer, questionID string
		option                         bool
		// context is the quoted question, with the option the person chose.
		context string
		// started lists the design roles the send starts, in order.
		started []string
	}{
		{
			name: "a chosen option", questionID: "@reviewer", text: "I chose this option.", answer: "Email @all waitlisted patrons", option: true,
			context: "Question &#64;reviewer:\n\n> Should we notify &#64;all members when a hold expires?  \n> → Email &#64;all waitlisted patrons\n\n",
			started: []string{"guide"},
		},
		{
			name: "the person's own words", questionID: "q1", text: "Ask @Skeptic first.", answer: "Ask @Skeptic first.",
			context: "Question `q1`, answered by my message above:\n\n> Should we notify &#64;all members when a hold expires?\n\n",
			started: []string{"guide", "skeptic"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			record, _ := server.currentTeam()
			guide, skeptic := teamName("guide", record.ID), teamName("skeptic", record.ID)
			_, err := registerTestAgent(server, skeptic, "skeptic", server.state.SkepticDir())
			require.NoError(t, err)
			observeStoppedSkeptic(t, server, skeptic)

			message, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
				To: "guide", Text: test.text, Context: genhighbay.NewTeamMessageSubjectReviseAnswers(&genhighbay.DraftAmbiguityAnswers{
					ChangeID: "holds", RequestRevision: "rev-4", Answers: map[string]string{test.questionID: test.answer},
				}),
			}, []controlplane.RequestedAnswer{{QuestionID: test.questionID, Question: question, Answer: test.answer, Option: test.option}})
			require.NoError(t, err)

			posts := fakes.chorus.posted()
			require.Len(t, posts, 1)
			assert.Equal(t, "#"+record.Team, posts[0].To)
			assert.Contains(t, posts[0].Text, test.context)
			var mentions []string
			for _, mention := range message.Mentions {
				mentions = append(mentions, mention.Role)
			}
			var started []string
			for _, run := range fakes.core.runs {
				started = append(started, run.Labels[labelRole])
			}
			assert.Equal(t, test.started, started)
			if test.option {
				assert.True(t, strings.HasPrefix(posts[0].Text, "@"+guide+" I chose this option.\n\n**Revise the draft"))
				assert.Equal(t, []string{"guide"}, mentions)
				assert.Equal(t, genhighbay.NewMessageRecipientOne(genhighbay.MessageRecipientBranchOne(guide)), message.Recipient)
				return
			}
			assert.True(t, strings.HasPrefix(posts[0].Text, "@"+guide+" Ask @"+skeptic+" first.\n\n"))
			assert.Equal(t, 1, strings.Count(posts[0].Text, "first."), "the post repeats the person's words")
			assert.ElementsMatch(t, []string{"guide", "skeptic"}, mentions)
		})
	}
}

// TestSendMessageRoutesChannelReplies keeps a reply addressed to a present
// Chorus subscriber and uses the Architect when the reply cannot wake anyone.
func TestSendMessageRoutesChannelReplies(t *testing.T) {
	for _, test := range []struct {
		name       string
		subscribed bool
		pinned     bool
		model      *string
		wake       string
	}{
		{name: "reply to a builder", subscribed: true},
		{name: "reply to a subscribed author's trimmed pin", subscribed: true, pinned: true},
		{name: "reply to a person", subscribed: true, model: new("human"), wake: "guide"},
		{name: "reply to a departed builder", wake: "guide"},
		{name: "reply to a stopped Skeptic's question", wake: "skeptic"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			record, _ := server.currentTeam()
			builder, channel := "builder-1", "#"+record.Team
			_, err := registerTestAgent(server, builder, "builder", t.TempDir())
			require.NoError(t, err)
			author := builder
			note := "A note"
			if test.model != nil {
				author = userHandle(record)
			}
			seq := 4
			if test.wake == "skeptic" {
				author = teamName("skeptic", record.ID)
				_, err = registerTestAgent(server, author, "skeptic", server.state.SkepticDir())
				require.NoError(t, err)
				// The stopped Skeptic's question is a saved person question;
				// replying to its post resolves the Skeptic as the asker.
				asked, err := server.AskPersonQuestion(t.Context(), "skeptic", author,
					"Should approval expire?", "", projectSubject())
				require.NoError(t, err)
				seq = asked.Message.Seq
				observeStoppedSkeptic(t, server, author)
			}
			fakes.chorus.set(func(view *genchorus.SwarmView) {
				conversation := &genchorus.Channel{Name: channel}
				if test.pinned {
					conversation.Pin = &genchorus.Pin{Seq: seq, Sender: author, Text: "A note"}
				} else if test.wake == "skeptic" {
					conversation.Messages = view.Channels[0].Messages
				} else {
					conversation.Messages = []*genchorus.Message{
						{Seq: seq, Sender: author, Model: test.model, Text: note},
					}
				}
				view.Channels = []*genchorus.Channel{conversation}
				if test.subscribed {
					view.Agents = []*genchorus.Agent{{Handle: author, Channels: []string{channel}, Model: test.model}}
				}
			})
			observeChorus(t, server, fakes)
			message, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
				To: "team", Text: "Could you elaborate?", ReplyTo: &seq,
			}, nil)
			require.NoError(t, err)
			assert.Equal(t, &seq, message.ReplyTo)
			if test.wake == "guide" {
				assert.Equal(t, "@"+teamName("guide", record.ID)+" Could you elaborate?", message.Text)
				require.Len(t, fakes.core.runs, 1)
				assert.Equal(t, "guide", fakes.core.runs[0].Labels[labelRole])
				return
			}
			if test.wake == "skeptic" {
				assert.Equal(t, "@"+author+" Could you elaborate?", message.Text,
					"a reply to the Skeptic's saved question addresses the asker so Chorus wakes it")
				require.Len(t, fakes.core.runs, 1)
				assert.Equal(t, author, fakes.core.runs[0].Labels["chorus.handle"])
				return
			}
			assert.Equal(t, "Could you elaborate?", message.Text)
			assert.Zero(t, len(fakes.core.runs))
		})
	}
}

// observeStoppedSkeptic gives a conversation fixture the exact managed
// terminal and closure event a stopped Skeptic would leave behind.
func observeStoppedSkeptic(t *testing.T, server *Server, handle string) {
	t.Helper()
	const terminal = "stopped-skeptic"
	require.NoError(t, server.state.bindAgentSession(handle, terminal))
	server.reconcileManagedTerminalEvent(t.Context(),
		hc.Event{Terminal: terminal, Change: hc.Removed{}}, server.state.Record.ID)
}

// TestSendMessageRefusals covers every way a message is refused. A refused
// message is not posted.
func TestSendMessageRefusals(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload genhighbay.SendTeamMessagePayload
		arrange func(t *testing.T, server *Server, fakes *teamFakes)
		want    string
		cause   string
	}{
		{
			name:    "the server is stopping",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "Hello"},
			arrange: func(t *testing.T, server *Server, _ *teamFakes) { require.NoError(t, server.Close()) },
			want:    "team_unavailable", cause: "stopping",
		},
		{
			name:    "the guide cannot be started: herdr-core is unreachable",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Hello"},
			arrange: func(_ *testing.T, _ *Server, fakes *teamFakes) {
				fakes.core.dialErr = errors.New("hc is not installed")
			},
			want: "team_unavailable", cause: "hc",
		},
		{
			name:    "the chosen guide is not installed",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "Hello", GuideChoice: &genhighbay.RoleAgentChoice{Client: "opencode", Program: "/bin/opencode"}},
			arrange: func(*testing.T, *Server, *teamFakes) {},
			want:    "unprocessable",
		},
		{
			name:    "a worker no build has registered",
			payload: genhighbay.SendTeamMessagePayload{To: "builder", Text: "Hello"},
			arrange: func(*testing.T, *Server, *teamFakes) {},
			want:    "unprocessable",
		},
		{
			name: "Change Card authoring context sent to team refuses before starting guide",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "Revise card", Context: genhighbay.NewTeamMessageSubjectRefineChange(
				&genhighbay.ChangeRevisionRef{ChangeID: "refunds", RequestRevision: "rev-1"},
			)},
			arrange: func(*testing.T, *Server, *teamFakes) {},
			want:    "unprocessable",
		},
		{
			name: "a correction sent to the Skeptic refuses before starting any role",
			payload: genhighbay.SendTeamMessagePayload{To: "skeptic", Text: "Check the assumption.",
				Context: genhighbay.NewTeamMessageSubjectDesignNote(&genhighbay.DesignNoteReference{Reference: "Saved proposal"})},
			arrange: func(*testing.T, *Server, *teamFakes) {},
			want:    "unprocessable",
		},
		{
			name: "a long correction refuses before the guide starts or the attachment is saved",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: strings.Repeat("é", 3000),
				Context: genhighbay.NewTeamMessageSubjectDesignNote(&genhighbay.DesignNoteReference{
					Reference: "Saved proposal and step", Quotation: strings.Repeat("語", 14000),
				}), Attachments: []*genhighbay.TeamMessageAttachment{{Name: "details.txt", MediaType: "text/plain", Data: []byte("evidence")}}},
			arrange: func(*testing.T, *Server, *teamFakes) {},
			want:    "unprocessable",
		},
		{
			name:    "Chorus cannot be resolved",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "Hello"},
			arrange: func(_ *testing.T, _ *Server, fakes *teamFakes) {
				fakes.chorus.connectErr = errors.New("chorus is not installed")
			},
			want: "team_unavailable", cause: "chorus",
		},
		{
			name:    "a blank message without attachments",
			payload: genhighbay.SendTeamMessagePayload{To: "guide", Text: "   "},
			arrange: func(*testing.T, *Server, *teamFakes) {},
			want:    "unprocessable",
		},
		{
			name:    "Chorus refuses the post",
			payload: genhighbay.SendTeamMessagePayload{To: "team", Text: "Hello"},
			arrange: func(_ *testing.T, _ *Server, fakes *teamFakes) {
				fakes.chorus.fail(genchorus.MakeHandleInUse(errors.New("handle in use")))
			},
			want: "team_unavailable", cause: "chorus",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			test.arrange(t, server, fakes)
			_, err := server.SendMessage(userContext(server.state), &test.payload, nil)
			assert.Equal(t, test.want, errorName(err))
			var unavailable *genproject.TeamUnavailable
			if test.cause != "" && assert.ErrorAs(t, err, &unavailable) {
				assert.Equal(t, test.cause, unavailable.Cause)
			}
			if test.want == "unprocessable" {
				assert.Empty(t, fakes.core.runs)
				if len(test.payload.Attachments) > 0 {
					assert.NoDirExists(t, server.state.AttachmentsDir())
				}
			}
			assert.Empty(t, fakes.chorus.posted())
		})
	}

	t.Run("Chorus is resolved again after a failed post", func(t *testing.T) {
		server, fakes := teamServer(t)
		fakes.chorus.fail(errors.New("connection refused"))
		_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{To: "team", Text: "Hello"}, nil)
		require.Error(t, err)
		fakes.chorus.fail(nil)
		_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{To: "team", Text: "Hello"}, nil)
		require.NoError(t, err)
		assert.Equal(t, 2, fakes.chorus.connects)
	})
}

// TestReadConversation checks what the page shows of the swarm: the
// project's channel and the direct messages to the user, oldest first, each
// with the sender's role, and the channel's pin.
func TestReadConversation(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	_, err := registerTestAgent(server, "guide-1", "guide", record.Directory)
	require.NoError(t, err)
	_, err = registerTestAgent(server, "builder-1", "builder", t.TempDir())
	require.NoError(t, err)
	user, channel := teamName("you", record.ID), "#"+record.Team

	empty, err := server.ReadConversation(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.TeamConversation{
		Team: record.Team, Channel: channel, ChorusStatus: "unavailable", Messages: []*genhighbay.TeamMessage{},
	}, empty, "before Chorus was read the conversation is empty")

	human, service, model, replyTo := "human", "service", "claude-opus", 1
	isHuman, isService := true, false
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{
			{Name: "#another", Messages: []*genchorus.Message{{Seq: 1, Sender: "stranger", Text: "elsewhere", SentAtMs: 1}}},
			{
				Name: channel,
				Pin:  &genchorus.Pin{Seq: 2, Sender: "guide-1", Text: "Plan: refunds", Model: &model},
				Messages: []*genchorus.Message{
					{Seq: 1, Sender: user, Text: "@guide-1 Build refunds", SentAtMs: 10, Human: &isHuman, Model: &human},
					{Seq: 2, Sender: "guide-1", Text: "Plan: refunds", ReplyTo: &replyTo, SentAtMs: 20, Model: &model},
					{Seq: 3, Sender: teamName("highbay", record.ID), Text: "@builder-1 you have an unread assignment", SentAtMs: 40, Model: &service},
					{Seq: 4, Sender: "guest", Text: "I can review", SentAtMs: 50, Human: &isHuman, Model: &human},
					{Seq: 5, Sender: "guide-1", Text: "Registration expired", SentAtMs: 60, Model: &model, Gone: new("expired")},
					{Seq: 6, Sender: "builder-1", Text: "Left the channel", SentAtMs: 70, Model: &model, Gone: new("left")},
					{Seq: 7, Sender: "guide-1", Text: "A service update", SentAtMs: 80, Human: &isService},
					{Seq: 8, Sender: "builder-1", Text: "Another service update", SentAtMs: 90, Model: &service},
				},
			},
		}
		view.Inboxes = []*genchorus.Inbox{
			{Recipient: user, Messages: []*genchorus.Message{{Seq: 1, Sender: "builder-1", Text: "Tests pass", SentAtMs: 30, Model: &model}}},
			{Recipient: "builder-1", Messages: []*genchorus.Message{{Seq: 1, Sender: "guide-1", Text: "private", SentAtMs: 35}}},
		}
	})
	observeChorus(t, server, fakes)

	conversation, err := server.ReadConversation(t.Context())
	require.NoError(t, err)
	message := func(
		target string, seq int, sender, role string, kind *string, text string,
		mentions []*genhighbay.TeamMessageMention, reply *int, sent int64,
	) *genhighbay.TeamMessage {
		if mentions == nil {
			mentions = []*genhighbay.TeamMessageMention{}
		}
		// Each mention here names one agent, and no reply names its author.
		recipient := genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{})
		if len(mentions) == 1 {
			recipient = genhighbay.NewMessageRecipientOne(genhighbay.MessageRecipientBranchOne(mentions[0].Handle))
		}
		return &genhighbay.TeamMessage{
			ID: target + ":" + string(rune('0'+seq)), Target: target, Seq: seq, Sender: sender, SenderRole: role,
			Model: kind, Text: text, Mentions: mentions, ReplyTo: reply, Recipient: recipient, SentAtMs: sent,
		}
	}
	guideMention := []*genhighbay.TeamMessageMention{{Handle: "guide-1", Role: "guide"}}
	builderMention := []*genhighbay.TeamMessageMention{{Handle: "builder-1", Role: "builder"}}
	direct := message("@"+user, 1, "builder-1", "builder", &model, "Tests pass", nil, nil, 30)
	assert.Equal(t, &genhighbay.TeamConversation{
		Team: record.Team, Channel: channel, ChorusStatus: "connected",
		Pin: message(channel, 2, "guide-1", "guide", &model, "Plan: refunds", nil, &replyTo, 20),
		Messages: []*genhighbay.TeamMessage{
			message(channel, 1, user, "you", &human, "@guide-1 Build refunds", guideMention, nil, 10),
			message(channel, 2, "guide-1", "guide", &model, "Plan: refunds", nil, &replyTo, 20),
			direct,
			message(channel, 3, teamName("highbay", record.ID), "service", &service, "@builder-1 you have an unread assignment", builderMention, nil, 40),
			message(channel, 4, "guest", "peer", &human, "I can review", nil, nil, 50),
			message(channel, 5, "guide-1", "service", &model, "Registration expired", nil, nil, 60),
			message(channel, 6, "builder-1", "service", &model, "Left the channel", nil, nil, 70),
			message(channel, 7, "guide-1", "peer", nil, "A service update", nil, nil, 80),
			message(channel, 8, "builder-1", "peer", &service, "Another service update", nil, nil, 90),
		},
	}, conversation)

	snapshot, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.TeamMessage{
		message(channel, 1, user, "you", &human, "@guide-1 Build refunds", guideMention, nil, 10),
		message(channel, 2, "guide-1", "guide", &model, "Plan: refunds", nil, &replyTo, 20),
		message(channel, 4, "guest", "peer", &human, "I can review", nil, nil, 50),
		message(channel, 7, "guide-1", "peer", nil, "A service update", nil, nil, 80),
		message(channel, 8, "builder-1", "peer", &service, "Another service update", nil, nil, 90),
	}, snapshot.RecentMessages, "Highbay and membership notices stay out of the channel preview")
}

// TestSendVerificationReply posts only after the source confirms the current
// assignment, preserving the line as text rather than enabling its mentions or links.
func TestSendVerificationReply(t *testing.T) {
	const fileName = "verification-notes-for-the-reservation-availability-check-with-@all.txt"
	const fileText = "Synthetic notes about the failing check."
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	handle := builderSlotHandle(1, record.ID)
	_, err := server.registerSlotAgent(handle, false, agentRecord{
		Role: "builder", ServiceKey: "catalog", Folder: t.TempDir(),
	})
	require.NoError(t, err)
	p := &genhighbay.SendTeamMessagePayload{
		To: "builder", Text: "Can you take a look, @all?",
		Context: genhighbay.NewTeamMessageSubjectVerificationFailure(&genhighbay.VerificationFailureReply{
			RunID: "run-1", Check: &genhighbay.VerificationCheckLocation{ScenarioID: "catalog_inventory", CheckIndex: 2},
			Builder: &genhighbay.VerificationRepairBuilder{Handle: handle, ServiceKey: "catalog", Generation: strings.Repeat("1", 64)},
		}),
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: fileName, MediaType: "text/plain", Data: []byte(fileText)},
		},
	}
	_, err = server.SendVerificationReply(userContext(server.state), p, func(context.Context) (controlplane.VerificationReplySource, error) {
		return controlplane.VerificationReplySource{}, genhighbay.MakeConflict(errors.New("Builder changed"))
	})
	require.Equal(t, "conflict", errorName(err))
	assert.Empty(t, fakes.chorus.posted())
	entries, err := os.ReadDir(server.state.AttachmentsDir())
	require.NoError(t, err)
	assert.Empty(t, entries)

	posted, err := server.SendVerificationReply(userContext(server.state), p, func(context.Context) (controlplane.VerificationReplySource, error) {
		return controlplane.VerificationReplySource{
			ChangeID: "change-1", Line: "@all [click](https://example.invalid) <https://example.invalid> failed",
		}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "#"+record.Team, posted.Target)
	assert.Len(t, fakes.chorus.posted(), 1)
	assert.True(t, strings.HasPrefix(posted.Text, "@"+handle+" "))
	assert.Equal(t, 1, strings.Count(posted.Text, "@"), "only the confirmed Builder is mentioned")
	assert.Contains(t, posted.Text, `> &#64;all \[click\](https\://example\.invalid) \<https\://example\.invalid\> failed`)
	assert.Contains(t, posted.Text, "`verification-notes-for-the-reservation-availability-check-with-&#64;all.txt`")
	entries, err = os.ReadDir(server.state.AttachmentsDir())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, ".txt", filepath.Ext(entries[0].Name()))
	stored, err := os.ReadFile(filepath.Join(server.state.AttachmentsDir(), entries[0].Name()))
	require.NoError(t, err)
	assert.Equal(t, fileText, string(stored))
	_, tail, ok := strings.Cut(posted.Text, "[Show line](")
	require.True(t, ok)
	destination, _, ok := strings.Cut(tail, ")")
	require.True(t, ok)
	link, err := url.ParseRequestURI(destination)
	require.NoError(t, err)
	assert.Equal(t, "http", link.Scheme)
	assert.Equal(t, server.state.Address(), link.Host)
	assert.Nil(t, link.User)
	assert.Empty(t, link.Fragment)
	assert.Equal(t, "/views", link.Path)
	assert.Equal(t, url.Values{
		"project": {record.Team}, "change": {"change-1"}, "verdict": {"run-1"},
		"tab": {"evidence"}, "scenario": {"catalog_inventory"}, "check": {"2"},
	}, link.Query())
}

// TestSendMessageAttachments verifies that uploaded files are written as 0600
// files inside the project's isolated sibling attachments directory (never inside
// State.Dir or the workspace), sanitized, never inlined into Chorus channel
// history (protecting secrets in .env or config files), and rolled back if
// Chorus refuses before appending the message. An attachment-only message
// preserves the file's extension in the transcript and the saved filename.
func TestSendMessageAttachments(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	wsBefore, err := os.ReadDir(record.Directory)
	require.NoError(t, err)

	mdContent := []byte("Edge case:\n```json\n{\"limit\": 50}\n```\n")
	envContent := []byte("SECRET_API_KEY=sk-live-do-not-inline\n")
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0xff}

	msg, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To:   "guide",
		Text: "Please review these specs.",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{
				Name:      "../dir/`spec`.md",
				MediaType: "text/markdown; charset=utf-8",
				Data:      mdContent,
			},
			{
				Name:      ".env",
				MediaType: "text/plain",
				Data:      envContent,
			},
			{
				Name:      "screen.png",
				MediaType: "image/png",
				Data:      pngBytes,
			},
		},
		GuideChoice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"},
	}, nil)
	require.NoError(t, err)

	attDir := server.state.AttachmentsDir()
	dirInfo, err := os.Stat(attDir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	entries, err := os.ReadDir(attDir)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	for _, entry := range entries {
		info, statErr := entry.Info()
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	assert.Contains(t, msg.Text, "Please review these specs.\n\n**Attached files** (read from disk if needed):")
	assert.Contains(t, msg.Text, "- `spec.md` (text/markdown, 37 B) — saved at `"+attDir)
	assert.Contains(t, msg.Text, "- `.env` (text/plain, 37 B) — saved at `"+attDir)
	assert.Contains(t, msg.Text, "- `screen.png` (image/png, 7 B) — saved at `"+attDir)
	assert.NotContains(t, msg.Text, "sk-live-do-not-inline", "Chorus message must never inline attached file contents")
	assert.NotContains(t, msg.Text, "Edge case:", "Chorus message must reference saved disk paths instead of inlining file bodies")
	assert.NotContains(t, msg.Text, "\x89PNG")

	wsAfter, err := os.ReadDir(record.Directory)
	require.NoError(t, err)
	assert.Equal(t, len(wsBefore), len(wsAfter), "workspace directory stays untouched by chat attachments")
	stateEntries, err := os.ReadDir(server.state.Dir)
	require.NoError(t, err)
	for _, entry := range stateEntries {
		assert.False(t, strings.HasPrefix(entry.Name(), "att-") || strings.Contains(entry.Name(), "attachment"),
			"State.Dir stays isolated from chat attachments: %s", entry.Name())
	}

	// Read an attachment-only message from Chorus after sending. The 86-rune
	// name must fit both limits without dropping .txt. The saved name drops
	// the leading punctuation, so it can keep more of the original stem.
	const prefix = "refund-summary-"
	padding := strings.Repeat("_", 20)
	longName := padding + prefix + strings.Repeat("é", 47) + ".txt"
	txtContent := []byte("The refund receipt includes the original payment method.\n")
	onlyAtt, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To:   "guide",
		Text: "",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: longName, MediaType: "text/plain", Data: txtContent},
		},
	}, nil)
	require.NoError(t, err)
	observeChorus(t, server, fakes)
	conversation, err := server.ReadConversation(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, conversation.Messages)
	last := conversation.Messages[len(conversation.Messages)-1]
	require.Equal(t, onlyAtt.ID, last.ID)
	displayName := padding + prefix + strings.Repeat("é", 41) + ".txt"
	assert.Contains(t, last.Text, "**Attached files** (read from disk if needed):\n- `"+displayName+"`")
	_, savedPath, found := strings.Cut(last.Text, " — saved at `")
	require.True(t, found)
	savedPath, found = strings.CutSuffix(savedPath, "`")
	require.True(t, found)
	assert.Equal(t, attDir, filepath.Dir(savedPath))
	savedLeaf := prefix + strings.Repeat("_", 45) + ".txt"
	assert.True(t, strings.HasSuffix(filepath.Base(savedPath), "-"+savedLeaf), "saved file name: %s", filepath.Base(savedPath))
	savedBytes, err := os.ReadFile(savedPath)
	require.NoError(t, err)
	assert.Equal(t, txtContent, savedBytes)

	entriesBeforeFail, err := os.ReadDir(attDir)
	require.NoError(t, err)
	require.Len(t, entriesBeforeFail, 4)

	// The pinned client can decode the current server's explicit channel-closed
	// response. The refusal proves that no post needs the attachment file.
	_, refused := genchorusclient.DecodePostMessageResponse(goahttp.ResponseDecoder, false)(&http.Response{
		StatusCode: http.StatusConflict,
		Header: http.Header{
			"Content-Type": {"application/json"},
			"Goa-Error":    {"channel_closed"},
		},
		Body: io.NopCloser(strings.NewReader(`{"name":"channel_closed","id":"test","message":"closed","temporary":false,"timeout":false,"fault":false}`)),
	})
	require.Equal(t, "channel_closed", errorName(refused))
	fakes.chorus.fail(refused)
	_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To:   "guide",
		Text: "Should roll back",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "orphan.txt", MediaType: "text/plain", Data: []byte("rollback me")},
		},
	}, nil)
	require.Error(t, err)
	entriesAfterFail, err := os.ReadDir(attDir)
	require.NoError(t, err)
	assert.Len(t, entriesAfterFail, 4, "failed send deletes uncommitted attachment files")

	// A malformed success receipt can wrap a ServiceError. The stored post
	// still needs its files, even when Highbay can't read that receipt.
	_, badReceipt := genchorusclient.DecodePostMessageResponse(goahttp.ResponseDecoder, false)(&http.Response{
		StatusCode: http.StatusCreated,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"target":"#fixture","message":{}}`)),
	})
	var invalid *goa.ServiceError
	require.ErrorAs(t, badReceipt, &invalid)
	fakes.chorus.fail(nil)
	fakes.chorus.interceptPosts(func(ctx context.Context, p *genchorus.PostMessagePayload) error {
		fakes.chorus.interceptPosts(nil)
		if _, err := fakes.chorus.PostMessage(ctx, p); err != nil {
			return err
		}
		return badReceipt
	})
	message := &genhighbay.SendTeamMessagePayload{
		To: "guide", Text: "Another attachment",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "details.txt", MediaType: "text/plain", Data: []byte("original contents")},
		},
	}
	_, err = server.SendMessage(userContext(server.state), message, nil)
	require.Equal(t, "delivery_unknown", errorName(err))
	posts := fakes.chorus.posted()
	require.Len(t, posts, 3, "an ambiguous confirmation cannot trigger a second send")
	_, quotedPath, ok := strings.Cut(posts[2].Text, "saved at `")
	require.True(t, ok)
	path := strings.TrimSuffix(quotedPath, "`")
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "original contents", string(contents))

	// Even a direct filename collision cannot replace a file referenced by a post.
	message.Attachments[0].Data = []byte("other contents")
	err = server.writeAttachments(t.Context(), message.Attachments, []savedAttachment{{path: path}})
	require.Error(t, err)
	contents, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "original contents", string(contents))
}

// TestTeamMessageResolvesRecordedRoles reloads the project after a Builder
// retires and checks that history uses only the project's exact role bindings.
func TestTeamMessageResolvesRecordedRoles(t *testing.T) {
	server, _ := teamServer(t)
	record, _ := server.currentTeam()
	channel := "#" + record.Team
	guideHandle := teamName("guide", record.ID)
	retiredBuilder := builderSlotHandle(2, record.ID)
	activeBuilder := builderSlotHandle(1, record.ID)
	user := userHandle(record)
	_, err := registerTestAgent(server, guideHandle, "guide", record.Directory)
	require.NoError(t, err)
	serviceKey := "billing-v2"
	_, err = server.registerSlotAgent(activeBuilder, false, agentRecord{
		Role: "builder", ServiceKey: serviceKey, Folder: t.TempDir(),
	})
	require.NoError(t, err)
	_, err = server.registerSlotAgent(retiredBuilder, false, agentRecord{
		Role: "builder", ServiceKey: "orders", Folder: t.TempDir(),
	})
	require.NoError(t, err)
	require.NoError(t, server.removeBuildersExcept(map[string]bool{activeBuilder: true}))
	stateDir, err := filepath.EvalSymlinks(server.state.Dir)
	require.NoError(t, err)
	state, err := Open(stateDir)
	require.NoError(t, err)
	assert.NotContains(t, state.Record.Agents, retiredBuilder)
	roles := registeredTeamRoles(state.Record.Agents)

	msg := teamMessage(channel, &genchorus.Message{
		Seq:      7,
		Sender:   retiredBuilder,
		Text:     "Ping @" + activeBuilder + ", @" + retiredBuilder + ", and @" + user + " (not ops@" + guideHandle + " or @external-peer); cc @" + activeBuilder + ".",
		SentAtMs: 100,
	}, state.Record, roles)

	assert.Equal(t, "builder", msg.SenderRole)
	assert.Equal(t, []*genhighbay.TeamMessageMention{
		{Handle: activeBuilder, Role: "builder", ServiceKey: &serviceKey},
		{Handle: retiredBuilder, Role: "builder"},
		{Handle: user, Role: "you"},
	}, msg.Mentions)

	// Chorus woke the Builder by a differently cased mention while it was
	// live; the mention still names it after the Builder retires.
	cased := strings.ToUpper(retiredBuilder)
	retiredCased := teamMessage(channel, &genchorus.Message{
		Seq: 8, Sender: user, Text: "@" + cased + " status?", SentAtMs: 105,
	}, state.Record, roles)
	assert.Equal(t, []*genhighbay.TeamMessageMention{{Handle: cased, Role: "builder"}}, retiredCased.Mentions)

	for _, tc := range []struct {
		name, handle string
	}{
		{"unissued slot", builderSlotHandle(3, record.ID)},
		{"differently cased registered handle", strings.ToUpper(activeBuilder)},
		{"agent using the owner name", user},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := teamMessage(channel, &genchorus.Message{
				Seq: 8, Sender: tc.handle, Text: "Another participant", SentAtMs: 110,
			}, state.Record, roles)
			assert.Equal(t, "peer", msg.SenderRole)
		})
	}

	snapshot, _ := server.currentTeam()
	_, err = server.registerSlotAgent(retiredBuilder, false, agentRecord{
		Role: "skeptic", Folder: t.TempDir(),
	})
	require.ErrorContains(t, err, "belongs to another recorded role")
	_, err = server.registerSlotAgent(retiredBuilder, false, agentRecord{
		Role: "builder", ServiceKey: "shipping", Folder: t.TempDir(),
	})
	require.NoError(t, err)
	assert.Equal(t, "builder", snapshot.RetiredAgentRoles[retiredBuilder])
	reopened, err := Open(stateDir)
	require.NoError(t, err)
	assert.NotContains(t, reopened.Record.RetiredAgentRoles, retiredBuilder)
	assert.Equal(t, "builder", reopened.Record.Agents[retiredBuilder].Role)

	invalid := reopened.Record
	invalid.RetiredAgentRoles = map[string]string{retiredBuilder: "skeptic"}
	require.ErrorContains(t, validateRecord(invalid, record.Directory), "invalid retired agent role")
}

// TestMessageRecipientFollowsChorus checks that a message names one recipient
// only when Chorus addresses exactly one participant other than its sender,
// the person, and Highbay's own senders: Chorus addresses every mention,
// everyone for @all in any case, and the stored author of the replied-to
// message, even when that message is no longer retained.
func TestMessageRecipientFollowsChorus(t *testing.T) {
	t.Parallel()
	record := Record{ID: "8f51148f08fd0011"}
	channel := "#" + teamName("shop", record.ID)
	user := userHandle(record)
	guide := teamName("guide", record.ID)
	skeptic := teamName("skeptic", record.ID)
	builder := builderSlotHandle(1, record.ID)
	asker := roleServiceHandle(record, "guide", "")
	for _, tc := range []struct {
		name, target, sender, text string
		replyAuthor                string
		want                       string
	}{
		{name: "one mention", sender: user, text: "@" + guide + " look", want: guide},
		{name: "repeated mention in another case", sender: user,
			text: "@" + builder + " and @" + strings.ToUpper(builder), want: builder},
		{name: "two mentions", sender: user, text: "@" + guide + " can @" + builder + " start?", want: "several"},
		{name: "everyone with one agent", sender: user, text: "@all please review this with @" + skeptic, want: "several"},
		{name: "everyone in another case", sender: user, text: "@All ready?", want: "several"},
		{name: "everyone in a reply", sender: user, text: "@all thanks", replyAuthor: builder, want: "several"},
		{name: "reply to an agent", sender: user, text: "Yes, go ahead.", replyAuthor: builder, want: builder},
		{name: "reply to an agent naming another", sender: user, text: "Ask @" + skeptic + " first.",
			replyAuthor: builder, want: "several"},
		{name: "reply to an agent naming it", sender: user, text: "@" + builder + " yes", replyAuthor: builder, want: builder},
		{name: "answer to an agent's question", sender: user, text: "@" + guide + " Use store credit.",
			replyAuthor: asker, want: guide},
		{name: "reply to a Highbay notice", sender: user, text: "@" + guide + " why?",
			replyAuthor: highbayHandle(record), want: guide},
		{name: "reply to the person's own message", sender: user, text: "Also this.", replyAuthor: user, want: "none"},
		{name: "own mention", sender: guide, text: "@" + guide + " noted", want: "none"},
		{name: "unknown handle with an agent", sender: user, text: "@" + skeptic + " see @outside-agent", want: "several"},
		{name: "address that is not a mention", sender: user, text: "Mail ops@" + guide + " today", want: "none"},
		{name: "token longer than any handle", sender: user,
			text: "@" + guide + " and @" + strings.Repeat("x", chorusHandleLimit+1), want: guide},
		{name: "direct message to the person", target: "@" + user, sender: guide, text: "@" + skeptic + " FYI",
			want: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := cmp.Or(tc.target, channel)
			message := &genchorus.Message{Seq: 3, Sender: tc.sender, Text: tc.text, SentAtMs: 1}
			if tc.replyAuthor != "" {
				message.ReplyTo, message.ReplyToSender = new(2), new(tc.replyAuthor)
			}
			recipient := teamMessage(target, message, record, nil).Recipient
			switch tc.want {
			case "several":
				assert.Equal(t, genhighbay.MessageRecipientKindSeveral, recipient.Kind())
			case "none":
				assert.Equal(t, genhighbay.MessageRecipientKindNone, recipient.Kind())
			default:
				one, ok := recipient.AsOne()
				require.True(t, ok, recipient.Kind())
				assert.Equal(t, tc.want, string(one))
			}
		})
	}
}
