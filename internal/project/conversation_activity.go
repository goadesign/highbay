// This file derives the positions a person can mark seen from Chorus's
// retained, readable messages.
package project

import (
	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// conversationActivity reports both logical targets, including before either
// stream has a readable post. A positive sequence always owns its generation.
func conversationActivity(
	view *genchorus.SwarmView, channel *genchorus.Channel, channelName, owner string,
) *genhighbay.ConversationActivity {
	activity := &genhighbay.ConversationActivity{
		Channel: &genhighbay.ConversationPosition{Target: channelName},
		Inbox:   &genhighbay.ConversationPosition{Target: "@" + owner},
	}
	if channel != nil {
		activity.Channel.Generation = channel.Generation
		latestIncoming(activity.Channel, channel.Messages, owner)
	}
	for _, inbox := range view.Inboxes {
		if inbox.Recipient != owner {
			continue
		}
		// Chorus exposes the inbox generation on its retained messages.
		if len(inbox.Messages) > 0 {
			last := inbox.Messages[len(inbox.Messages)-1]
			if last.Position != nil {
				activity.Inbox.Generation = &last.Position.Generation
			}
		}
		latestIncoming(activity.Inbox, inbox.Messages, owner)
		break
	}
	return activity
}

// latestIncoming selects the latest eligible message before any browser
// preview limit is applied. Chorus orders the retained messages oldest first.
func latestIncoming(
	position *genhighbay.ConversationPosition, messages []*genchorus.Message, owner string,
) {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if generation := incomingGeneration(message, owner); generation != nil {
			position.LatestIncomingSeq = message.Seq
			position.Generation = generation
			return
		}
	}
}

// incomingGeneration returns the generation a displayed incoming message can
// be marked seen in. Sender roles are presentation: a Highbay service question
// can appear under the agent who asked it.
func incomingGeneration(message *genchorus.Message, owner string) *string {
	switch {
	case message.Position == nil, message.Sender == owner:
	case message.Gone != nil, message.Departure != nil, message.ChannelClose != nil:
	case message.Human != nil && !*message.Human, message.Model != nil && *message.Model == "service":
	default:
		return &message.Position.Generation
	}
	return nil
}
