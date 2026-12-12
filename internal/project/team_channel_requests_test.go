// These tests cover Project channel requests, silent dismissal, word-safe
// summaries, and concurrent dismissal persistence through the team owner.
package project

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// TestChannelRequestReplyClearsOnlyItsParent uses the same send and read as
// the workspace. Two requests from one Builder can remain on the channel
// together, and acknowledging one is independent of the other.
func TestChannelRequestReplyClearsOnlyItsParent(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	user, channel := userHandle(record), "#"+record.Team
	builder := "builder-1"
	_, err := registerTestAgent(server, builder, "builder", t.TempDir())
	require.NoError(t, err)
	post := "I checked the existing API.\n\n@" + user + " Can I reuse the existing endpoint?\n" +
		"It already verifies the account.\n\nI am also writing the check."
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: channel, HeadSeq: 6, Messages: []*genchorus.Message{
				{Seq: 1, Sender: builder, Text: "@You Which amount is allowed?", SentAtMs: 1001},
				{
					Seq: 2, Sender: builder, SentAtMs: 1002,
					Text: post,
				},
				{Seq: 3, Sender: user, Human: new(true), Text: "@all Meeting moved", SentAtMs: 1003},
				{Seq: 4, Sender: "peer", Text: "Yes", ReplyTo: new(1), SentAtMs: 1004},
				{Seq: 5, Sender: user, Human: new(true), Text: "@builder-1 Thanks for the update", SentAtMs: 1005},
				{Seq: 6, Sender: "another-person", Human: new(true), Text: "Proceed", ReplyTo: new(1), SentAtMs: 1006},
			},
		}}
	})
	observeChorus(t, server, fakes)
	before, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, before.ChannelRequests, 2)
	assert.Equal(t, &genhighbay.TeamMessageRef{Channel: channel, Seq: 1, SentAtMs: 1001}, before.ChannelRequests[0].Message)
	assert.Equal(t, "Which amount is allowed?", before.ChannelRequests[0].Summary)
	assert.Equal(t, &genhighbay.TeamMessageRef{Channel: channel, Seq: 2, SentAtMs: 1002}, before.ChannelRequests[1].Message)
	assert.Equal(t, "Can I reuse the existing endpoint? It already verifies the account.", before.ChannelRequests[1].Summary)
	assert.False(t, before.ChannelHistoryIncomplete)
	require.Len(t, before.Snapshot.RecentMessages, 5)
	assert.True(t, before.Snapshot.RecentMessages[0].AddressesOwner)
	conversation, err := server.ReadConversation(t.Context())
	require.NoError(t, err)
	require.Len(t, conversation.Messages, 6)
	assert.True(t, conversation.Messages[1].AddressesOwner)
	assert.Equal(t, post, conversation.Messages[1].Text)

	reply, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "team", Text: "Got it", ReplyTo: new(2),
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, new(2), reply.ReplyTo)
	assert.Equal(t, "Got it", reply.Text, "a request from a departed Builder keeps its original recipient")
	assert.Empty(t, fakes.core.runs, "acknowledging the request cannot wake the Architect")

	observeChorus(t, server, fakes)
	after, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.NotEqual(t, before.Snapshot.ConversationVersion, after.Snapshot.ConversationVersion)
	assert.Equal(t, before.ChannelRequests[:1], after.ChannelRequests)
	assert.False(t, after.ChannelHistoryIncomplete)
}

// TestAgentSettlesItsOwnChannelRequest keeps the person's queue aligned with
// replies from the author while other participants' replies leave it alone.
func TestAgentSettlesItsOwnChannelRequest(t *testing.T) {
	t.Parallel()
	record := Record{ID: "abcdefghijkl"}
	const author, peer = "builder-1", "builder-2"
	roles := []*genhighbay.TeamRoleState{{Handle: author, Role: "builder"}, {Handle: peer, Role: "builder"}}
	channel := &genchorus.Channel{
		Name: "#project", HeadSeq: 6, Messages: []*genchorus.Message{
			{Seq: 1, Sender: author, Text: "@You May I reuse the endpoint?"},
			{Seq: 2, Sender: author, Text: "@You Which amount is allowed?"},
			{Seq: 3, Sender: peer, Text: "I think this is answered.", ReplyTo: new(1)},
			{Seq: 4, Sender: author, Text: "I found the existing policy."},
			{Seq: 5, Sender: userHandle(record), Text: "Reply without a human sender.", ReplyTo: new(2)},
			{Seq: 6, Sender: author, Model: new("service"), Text: "Service status message.", ReplyTo: new(2)},
		},
	}
	before, incomplete := channelRequests(channel, record, roles)
	require.False(t, incomplete)
	require.Len(t, before, 2)

	channel.HeadSeq = 7
	channel.Messages = append(channel.Messages, &genchorus.Message{
		Seq: 7, Sender: author, Text: "The approved design lets me reuse the endpoint.", ReplyTo: new(1),
	})
	after, incomplete := channelRequests(channel, record, roles)
	assert.False(t, incomplete)
	assert.Equal(t, before[1:], after, "the author settles only the original post named by the reply")

	channel.HeadSeq = 8
	channel.Messages = append(channel.Messages, &genchorus.Message{
		Seq: 8, Sender: author, Text: "@You Which amount is allowed for a refund?", ReplyTo: new(2),
	})
	after, incomplete = channelRequests(channel, record, roles)
	assert.False(t, incomplete)
	require.Len(t, after, 1)
	assert.Equal(t, 8, after[0].Message.Seq, "a new addressed question remains actionable")
}

// TestDismissMessageSilentPersistenceAndSafety proves server-owned silent
// dismissal posts nothing to Chorus, wakes no agent, shares one dismissed
// predicate across channelRequests / RecentMessages / ReadConversation,
// advances ConversationVersion, refuses mismatched channel recreations and
// non-existent sequences with conflict, and safely prunes without losing
// unretained dismissals on partial reads.
func TestDismissMessageSilentPersistenceAndSafety(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	channel := "#" + record.Team
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)

	// Unobserved Chorus returns 503 team_unavailable; wrong channel returns 422.
	var serviceErr *goa.ServiceError
	err = server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: "#other", Seq: 1, SentAtMs: 1000})
	require.ErrorAs(t, err, &serviceErr)
	assert.Equal(t, "unprocessable", serviceErr.Name)

	err = server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 1, SentAtMs: 1000})
	require.ErrorAs(t, err, &serviceErr)
	assert.Equal(t, "team_unavailable", serviceErr.Name)

	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: channel, HeadSeq: 12, Messages: []*genchorus.Message{
				{Seq: 10, Sender: guide, Text: "@You First question?", SentAtMs: 2010},
				{Seq: 12, Sender: guide, Text: "@You Second question?", SentAtMs: 2012},
			},
		}}
	})
	observeChorus(t, server, fakes)
	before, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, before.ChannelRequests, 2)
	assert.False(t, before.Snapshot.RecentMessages[0].Dismissed)
	assert.False(t, before.Snapshot.RecentMessages[1].Dismissed)

	// Above head, interior gap, and mismatched SentAtMs all return 409 conflict without writing.
	for _, tc := range []struct {
		name string
		ref  *genhighbay.TeamMessageRef
	}{
		{"above head", &genhighbay.TeamMessageRef{Channel: channel, Seq: 13, SentAtMs: 2013}},
		{"interior gap", &genhighbay.TeamMessageRef{Channel: channel, Seq: 11, SentAtMs: 2011}},
		{"wrong sent_at_ms", &genhighbay.TeamMessageRef{Channel: channel, Seq: 12, SentAtMs: 9999}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := server.DismissMessage(t.Context(), tc.ref)
			require.ErrorAs(t, err, &serviceErr)
			assert.Equal(t, "conflict", serviceErr.Name)
		})
	}
	assert.Empty(t, server.state.Record.DismissedMessages)

	// Below retention floor (< oldestSeq=10) is an idempotent no-op without writing.
	require.NoError(t, server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 5, SentAtMs: 1005}))
	assert.Empty(t, server.state.Record.DismissedMessages)

	// Exact match silently dismisses without posting to Chorus or starting any agent.
	postsBefore := len(fakes.chorus.posts)
	require.NoError(t, server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 12, SentAtMs: 2012}))
	assert.Equal(t, postsBefore, len(fakes.chorus.posts), "silent dismiss must never post to Chorus")
	assert.Empty(t, fakes.core.runs, "silent dismiss must never start or wake an agent")

	// Idempotent repeat returns nil without duplicating persisted entries.
	require.NoError(t, server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 12, SentAtMs: 2012}))
	assert.Len(t, server.state.Record.DismissedMessages, 1)

	after, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.NotEqual(t, before.Snapshot.ConversationVersion, after.Snapshot.ConversationVersion)
	require.Len(t, after.ChannelRequests, 1)
	assert.Equal(t, 10, after.ChannelRequests[0].Message.Seq)
	assert.False(t, after.Snapshot.RecentMessages[0].Dismissed)
	assert.True(t, after.Snapshot.RecentMessages[1].Dismissed)

	conv, err := server.ReadConversation(t.Context())
	require.NoError(t, err)
	require.Len(t, conv.Messages, 2)
	assert.False(t, conv.Messages[0].Dismissed)
	assert.True(t, conv.Messages[1].Dismissed)

	// Persists across project reload from disk.
	reloaded, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
	require.NoError(t, err)
	assert.Equal(t, []dismissedMessage{{Channel: channel, Seq: 12, SentAtMs: 2012}}, reloaded.Record.DismissedMessages)

	// Partial read missing seq 12 must NOT prune seq 12 when dismissing seq 13.
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: channel, HeadSeq: 13, Messages: []*genchorus.Message{
				{Seq: 10, Sender: guide, Text: "@You First question?", SentAtMs: 2010},
				{Seq: 13, Sender: guide, Text: "@You Third question?", SentAtMs: 2013},
			},
		}}
	})
	observeChorus(t, server, fakes)
	require.NoError(t, server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 13, SentAtMs: 2013}))
	assert.Equal(t, []dismissedMessage{
		{Channel: channel, Seq: 12, SentAtMs: 2012},
		{Channel: channel, Seq: 13, SentAtMs: 2013},
	}, server.state.Record.DismissedMessages, "partial read must never shrink retained dismissals")

	// Channel recreation: seq 12 now has a new SentAtMs -> old dismissal does NOT suppress it,
	// dismissing with old SentAtMs returns 409 conflict, and dismissing with new SentAtMs
	// prunes the stale incarnation and stores the new one cleanly.
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: channel, HeadSeq: 14, Messages: []*genchorus.Message{
				{Seq: 12, Sender: guide, Text: "@You Recreated seq 12?", SentAtMs: 9012},
				{Seq: 14, Sender: guide, Text: "@You Seq 14?", SentAtMs: 9014},
			},
		}}
	})
	observeChorus(t, server, fakes)
	recreated, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, recreated.ChannelRequests, 2, "recreated seq 12 with different SentAtMs must NOT be suppressed")
	err = server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 12, SentAtMs: 2012})
	require.ErrorAs(t, err, &serviceErr)
	assert.Equal(t, "conflict", serviceErr.Name)
	require.NoError(t, server.DismissMessage(t.Context(), &genhighbay.TeamMessageRef{Channel: channel, Seq: 12, SentAtMs: 9012}))
	assert.Contains(t, server.state.Record.DismissedMessages, dismissedMessage{Channel: channel, Seq: 12, SentAtMs: 9012})
	assert.NotContains(t, server.state.Record.DismissedMessages, dismissedMessage{Channel: channel, Seq: 12, SentAtMs: 2012})
}

// TestDismissMessageConcurrentPreservesBoth verifies that concurrent
// DismissMessage calls serialize record updates cleanly so both dismissals
// survive on disk and in ReadWorkspaceTeam under -race.
func TestDismissMessageConcurrentPreservesBoth(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	channel := "#" + record.Team
	guide := "guide-1"
	_, err := registerTestAgent(server, guide, "guide", t.TempDir())
	require.NoError(t, err)
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: channel, HeadSeq: 2, Messages: []*genchorus.Message{
				{Seq: 1, Sender: guide, Text: "@You First concurrent question?", SentAtMs: 3001},
				{Seq: 2, Sender: guide, Text: "@You Second concurrent question?", SentAtMs: 3002},
			},
		}}
	})
	observeChorus(t, server, fakes)

	refs := []*genhighbay.TeamMessageRef{
		{Channel: channel, Seq: 1, SentAtMs: 3001},
		{Channel: channel, Seq: 2, SentAtMs: 3002},
	}
	var wg sync.WaitGroup
	errs := make([]error, len(refs))
	start := make(chan struct{})
	for i, ref := range refs {
		wg.Go(func() {
			<-start
			errs[i] = server.DismissMessage(t.Context(), ref)
		})
	}
	close(start)
	wg.Wait()
	require.NoError(t, errors.Join(errs...))

	wt, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.Empty(t, wt.ChannelRequests)

	reloaded, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
	require.NoError(t, err)
	assert.ElementsMatch(t, []dismissedMessage{
		{Channel: channel, Seq: 1, SentAtMs: 3001},
		{Channel: channel, Seq: 2, SentAtMs: 3002},
	}, reloaded.Record.DismissedMessages)
}

// TestChannelRequestAddressOnlyPreview keeps a request readable when its
// addressed paragraph supplies only the person's mention.
func TestChannelRequestAddressOnlyPreview(t *testing.T) {
	record := Record{ID: "abcdefghijkl"}
	roles := []*genhighbay.TeamRoleState{{Handle: "skeptic-1", Role: "skeptic"}}
	for _, test := range []struct {
		name    string
		message string
		preview string
	}{
		{
			name: "use next top-level prose",
			message: "I reviewed the renewal rules.\n\n@" + userHandle(record) +
				":\n\n> Example policy.\n\nShould the original loan window apply?\n\nI am writing the checks.",
			preview: "Should the original loan window apply?",
		},
		{
			name:    "bare address",
			message: "@You",
			preview: "Mentioned you in Project channel.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests, incomplete := channelRequests(&genchorus.Channel{
				Name:    "#project",
				HeadSeq: 1,
				Messages: []*genchorus.Message{
					{Seq: 1, Sender: "skeptic-1", Text: test.message, SentAtMs: 1000},
				},
			}, record, roles)
			assert.False(t, incomplete)
			require.Len(t, requests, 1)
			assert.Equal(t, test.preview, requests[0].Summary)
		})
	}
}

// TestWordSafeActivityAndChannelSummary verifies that neither terminal activity
// nor channel request summaries slice words in half.
func TestWordSafeActivityAndChannelSummary(t *testing.T) {
	longTerminal := "Reviewing the nine services and verifying contract compatibility across billing, orders, notifications, and reporting modules now"
	trimmed := activityLine(longTerminal)
	assert.LessOrEqual(t, utf8.RuneCountInString(trimmed), observedActivityLimit)
	assert.True(t, strings.HasSuffix(trimmed, "…"))
	assert.False(t, strings.HasSuffix(strings.TrimSuffix(trimmed, "…"), "module"), "must cut cleanly at a word boundary")
	assert.True(t, strings.HasSuffix(strings.TrimSuffix(trimmed, "…"), "reporting"))

	longChannel := "@You: Should the nine services share one audit stream or keep separate per-service streams?\n" +
		strings.Repeat("We need to decide before drafting the event schema. ", 12)
	address, addressed := channelOwnerAddress(longChannel, "you-123")
	require.True(t, addressed)
	summary := channelRequestSummary(address)
	assert.False(t, strings.HasPrefix(summary, "@You"))
	assert.True(t, strings.HasPrefix(summary, "Should the nine services"))
	assert.LessOrEqual(t, utf8.RuneCountInString(summary), channelRequestSummaryLimit)
	assert.True(t, strings.HasSuffix(summary, "…"))
}

// TestChannelHistoryIncomplete keeps the known request and reports the gap
// when the channel owner no longer supplies an earlier sequence.
func TestChannelHistoryIncomplete(t *testing.T) {
	record := Record{ID: "abcdefghijkl"}
	roles := []*genhighbay.TeamRoleState{{Handle: "skeptic-1", Role: "skeptic"}}
	requests, incomplete := channelRequests(&genchorus.Channel{
		Name: "#project", HeadSeq: 507, Messages: []*genchorus.Message{
			{Seq: 500, Sender: "skeptic-1", Text: "@yOu Should the confirmation persist?", SentAtMs: 5000},
			{Seq: 501, Sender: "skeptic-1", Text: "Notes include me@you.dev.", SentAtMs: 5001},
			{Seq: 502, Sender: "skeptic-1", Text: "The example already includes @You in its text.", SentAtMs: 5002},
			{Seq: 503, Sender: "skeptic-1", Text: "Notes\n\n> @You quoted example.", SentAtMs: 5003},
			{Seq: 504, Sender: "skeptic-1", Text: "Notes\n\n```\n@You fenced example.\n```", SentAtMs: 5004},
			{Seq: 505, Sender: "skeptic-1", Text: "Notes\n\n    @You indented example.", SentAtMs: 5005},
			{Seq: 506, Sender: "skeptic-1", Text: "Notes\n\n- @You list example.", SentAtMs: 5006},
			{Seq: 507, Sender: "peer", Text: "Notes\n\n@You text from another participant.", SentAtMs: 5007},
		},
	}, record, roles)
	assert.True(t, incomplete)
	require.Len(t, requests, 1)
	assert.Equal(t, &genhighbay.TeamMessageRef{Channel: "#project", Seq: 500, SentAtMs: 5000}, requests[0].Message)
	assert.Equal(t, "Should the confirmation persist?", requests[0].Summary)
}

// TestChannelHistoryHasInteriorGap covers an append refusal after Chorus has
// assigned a sequence number. Later messages remain visible, but history has
// a gap even though the first message is still retained.
func TestChannelHistoryHasInteriorGap(t *testing.T) {
	record := Record{ID: "abcdefghijkl"}
	roles := []*genhighbay.TeamRoleState{{Handle: "skeptic-1", Role: "skeptic"}}
	requests, incomplete := channelRequests(&genchorus.Channel{
		Name: "#project", HeadSeq: 3, Messages: []*genchorus.Message{
			{Seq: 1, Sender: "skeptic-1", Text: "@You Should the confirmation persist?", SentAtMs: 1000},
			{Seq: 3, Sender: "skeptic-1", Text: "I reviewed the retry path.", SentAtMs: 1003},
		},
	}, record, roles)
	assert.True(t, incomplete)
	require.Len(t, requests, 1)
	assert.Equal(t, &genhighbay.TeamMessageRef{Channel: "#project", Seq: 1, SentAtMs: 1000}, requests[0].Message)
}
