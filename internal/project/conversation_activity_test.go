// This file checks that the workspace and transcript routes agree on which
// Chorus posts the person can mark seen.
package project

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genhighbayserver "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// TestConversationActivityRoutes follows a person reading two targets through
// empty history, a burst, channel recreation, and loss of the Chorus connection.
func TestConversationActivityRoutes(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	owner, channel := userHandle(record), "#"+record.Team
	cp := progressControlPlane(t, server, fakes)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	handler := controlplane.NewHTTPHandler(cp, func(*http.Request) (controlplane.Principal, error) {
		return controlplane.Principal{ID: record.Owner, CallerID: "person", Kind: controlplane.CallerUser}, nil
	})
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
		return reply
	}
	const optIn = "?conversation_activity=true"
	workspacePath := genhighbayserver.GetWorkspaceHighbayPath()
	conversationPath := genhighbayserver.GetTeamConversationHighbayPath()
	readWorkspace := func() *genhighbay.WorkspaceOverview {
		t.Helper()
		decode := genhighbayclient.DecodeGetWorkspaceResponse(goahttp.ResponseDecoder, false)
		result, err := decode(read(workspacePath + optIn).Result())
		require.NoError(t, err)
		return result.(*genhighbay.WorkspaceOverview)
	}
	readConversation := func() *genhighbay.TeamConversation {
		t.Helper()
		decode := genhighbayclient.DecodeGetTeamConversationResponse(goahttp.ResponseDecoder, false)
		result, err := decode(read(conversationPath + optIn).Result())
		require.NoError(t, err)
		return result.(*genhighbay.TeamConversation)
	}

	workspace := readWorkspace()
	assert.Equal(t, &genhighbay.ConversationActivity{
		Channel: &genhighbay.ConversationPosition{Target: channel},
		Inbox:   &genhighbay.ConversationPosition{Target: "@" + owner},
	}, workspace.ConversationActivity)

	changeChorus(t, server, fakes, func(view *genchorus.SwarmView) {
		view.Channels = []*genchorus.Channel{{Name: channel, Generation: new("1")}}
	})
	workspace = readWorkspace()
	require.NotNil(t, workspace.ConversationActivity)
	assert.Equal(t, &genhighbay.ConversationPosition{Target: channel, Generation: new("1")},
		workspace.ConversationActivity.Channel)

	changeChorus(t, server, fakes, func(view *genchorus.SwarmView) {
		messages := []*genchorus.Message{
			activityPost("guide", "1", 1),
			activityPost("peer", "1", 2),
		}
		for seq := 3; seq <= 8; seq++ {
			messages = append(messages, activityPost(owner, "1", seq))
		}
		question := activityPost(roleServiceHandle(record, "guide", ""), "1", 9)
		question.Model = new("service")
		service := activityPost("service", "1", 10)
		service.Human = new(false)
		departure := activityPost("guide", "1", 11)
		departure.Gone = new("expired")
		request := activityPost("peer", "1", 12)
		request.Departure = &genchorus.DepartureRequestEvent{}
		closeNotice := activityPost("peer", "1", 13)
		closeNotice.ChannelClose = &genchorus.ChannelCloseEvent{}
		view.Channels[0].Messages = append(messages, question, service, departure, request, closeNotice)
		view.Channels[0].HeadSeq = 13
		view.Inboxes = []*genchorus.Inbox{
			{Recipient: owner, HeadSeq: 1, Messages: []*genchorus.Message{activityPost("guide", "3", 1)}},
			{Recipient: "peer", HeadSeq: 1, Messages: []*genchorus.Message{activityPost("guide", "5", 1)}},
		}
	})
	workspace = readWorkspace()
	require.NotNil(t, workspace.ConversationActivity)
	assert.Equal(t, &genhighbay.ConversationActivity{
		Channel: &genhighbay.ConversationPosition{Target: channel, Generation: new("1"), LatestIncomingSeq: 2},
		Inbox:   &genhighbay.ConversationPosition{Target: "@" + owner, Generation: new("3"), LatestIncomingSeq: 1},
	}, workspace.ConversationActivity)
	for _, preview := range workspace.Team.RecentMessages {
		assert.Greater(t, preview.Seq, 2, "the bounded preview missed both readable incoming channel posts")
	}

	conversation := readConversation()
	seen := map[string]string{}
	for _, message := range conversation.Messages {
		assert.NotEqual(t, "@peer", message.Target, "another inbox is private")
		if message.IncomingGeneration != nil {
			seen[message.ID] = *message.IncomingGeneration
		}
	}
	assert.Equal(t, map[string]string{channel + ":1": "1", channel + ":2": "1", "@" + owner + ":1": "3"}, seen)
	for _, query := range []string{"", "?conversation_activity=false"} {
		assert.NotContains(t, read(workspacePath+query).Body.String(), `"conversation_activity"`)
		assert.NotContains(t, read(conversationPath+query).Body.String(), `"incoming_generation"`)
	}

	changeChorus(t, server, fakes, func(view *genchorus.SwarmView) {
		view.Channels[0].Generation = new("2")
		view.Channels[0].HeadSeq = 1
		view.Channels[0].Messages = []*genchorus.Message{activityPost("guide", "2", 1)}
	})
	workspace = readWorkspace()
	require.NotNil(t, workspace.ConversationActivity)
	assert.Equal(t, &genhighbay.ConversationPosition{Target: channel, Generation: new("2"), LatestIncomingSeq: 1},
		workspace.ConversationActivity.Channel)
	assert.Equal(t, "1", seen[channel+":1"], "an already delivered position still belongs to the old stream")
	replacement := readConversation()
	require.Len(t, replacement.Messages, 2)
	assert.Equal(t, new("2"), replacement.Messages[0].IncomingGeneration)

	fakes.chorus.fail(errors.New("fixture lost Chorus connection"))
	require.Eventually(t, func() bool {
		_, status := server.team.observed.chorusView()
		return status == "unavailable"
	}, 3*time.Second, 10*time.Millisecond)
	offline := readWorkspace()
	assert.Nil(t, offline.ConversationActivity, "an unavailable view is not an empty baseline")
	cached := readConversation()
	require.Len(t, cached.Messages, 2, "the visible cached transcript remains readable")
	for _, message := range cached.Messages {
		assert.Nil(t, message.IncomingGeneration, "cached messages cannot advance the mark")
	}
}

// activityPost supplies a readable, generation-scoped entry like the Chorus
// View response, with an ordering timestamp unique within each target.
func activityPost(sender, generation string, seq int) *genchorus.Message {
	sentAt := int64(1000 + seq)
	return &genchorus.Message{
		Sender: sender, Seq: seq, Text: "post " + strconv.Itoa(seq), SentAtMs: sentAt,
		Position: &genchorus.MessagePosition{
			Generation: generation, Anchor: strconv.FormatInt(sentAt, 10) + "-0",
		},
	}
}
