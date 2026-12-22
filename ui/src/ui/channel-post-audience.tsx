// ChannelPostAudience says, before the person sends, that an action with a
// fixed recipient posts to Project channel and which agent the post notifies.
// Only words the person typed carry live mentions, so only actions that post
// typed words also notify the agents those words mention.
export function ChannelPostAudience({ content, recipient, mentions }: {
  // content names what everyone can read, such as "this" or "your answer".
  content: string;
  // recipient is the agent the post notifies, such as "the Architect".
  recipient: string;
  // mentions is true when the post carries words the person typed.
  mentions: boolean;
}) {
  return (
    <p className="ui-channel-audience">
      Everyone in Project channel can read {content}. It notifies {recipient}{mentions ? " and anyone you @mention" : ""}.
    </p>
  );
}
