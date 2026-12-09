// These tests cover Project channel requests through the team owner.
package project

import (
	"testing"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{
			Name: channel, HeadSeq: 6, Messages: []*genchorus.Message{
				{Seq: 1, Sender: builder, Text: "@You Which amount is allowed?"},
				{Seq: 2, Sender: builder, Text: "@" + user + " Can I reuse the existing endpoint?"},
				{Seq: 3, Sender: user, Human: new(true), Text: "@all Meeting moved"},
				{Seq: 4, Sender: "peer", Text: "Yes", ReplyTo: new(1)},
				{Seq: 5, Sender: user, Human: new(true), Text: "@builder-1 Thanks for the update"},
				{Seq: 6, Sender: "another-person", Human: new(true), Text: "Proceed", ReplyTo: new(1)},
			},
		}}
	})
	observeChorus(t, server, fakes)
	before, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	require.Len(t, before.ChannelRequests, 2)
	assert.Equal(t, channel+":2", *before.ChannelRequests[0].MessageID)
	assert.Equal(t, channel+":1", *before.ChannelRequests[1].MessageID)
	assert.False(t, before.ChannelHistoryIncomplete)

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
	assert.Equal(t, before.ChannelRequests[1:], after.ChannelRequests)
	assert.False(t, after.ChannelHistoryIncomplete)
}

// TestChannelHistoryIncomplete keeps the known request and reports the gap
// when the channel owner no longer supplies an earlier sequence.
func TestChannelHistoryIncomplete(t *testing.T) {
	record := Record{ID: "abcdefghijkl"}
	roles := []*genhighbay.TeamRoleState{{Handle: "skeptic-1", Role: "skeptic"}}
	requests, incomplete := channelRequests(&genchorus.Channel{
		Name: "#project", HeadSeq: 502, Messages: []*genchorus.Message{
			{Seq: 500, Sender: "skeptic-1", Text: "@yOu Should the confirmation persist?"},
			{Seq: 501, Sender: "skeptic-1", Text: "Notes include me@you.dev."},
			{Seq: 502, Sender: "skeptic-1", Text: "The example already includes @You in its text."},
		},
	}, record, roles)
	assert.True(t, incomplete)
	require.Len(t, requests, 1)
	assert.Equal(t, "#project:500", *requests[0].MessageID)
}

// TestChannelHistoryHasInteriorGap covers an append refusal after Chorus has
// assigned a sequence number. Later messages remain visible, but history has
// a gap even though the first message is still retained.
func TestChannelHistoryHasInteriorGap(t *testing.T) {
	record := Record{ID: "abcdefghijkl"}
	roles := []*genhighbay.TeamRoleState{{Handle: "skeptic-1", Role: "skeptic"}}
	requests, incomplete := channelRequests(&genchorus.Channel{
		Name: "#project", HeadSeq: 3, Messages: []*genchorus.Message{
			{Seq: 1, Sender: "skeptic-1", Text: "@You Should the confirmation persist?"},
			{Seq: 3, Sender: "skeptic-1", Text: "I reviewed the retry path."},
		},
	}, record, roles)
	assert.True(t, incomplete)
	require.Len(t, requests, 1)
	assert.Equal(t, "#project:1", *requests[0].MessageID)
}
