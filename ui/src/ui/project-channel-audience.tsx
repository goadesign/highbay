// ProjectChannelAudience says, before the person sends, that everyone in
// Project channel can read their message. Every message the person sends from
// Highbay posts there, whichever agent it notifies.
export function ProjectChannelAudience({ id, notify }: {
  // id lets the editor that writes the message name this notice as its description.
  id?: string;
  // notify names the agents a sending control with a fixed recipient
  // notifies, as the notification pickers name them: "Architect", or
  // "Architect and anyone you @mention" when the post carries words the
  // person typed. Editors with a notification picker leave it out.
  notify?: string;
}) {
  return (
    <p id={id} className="ui-channel-audience">
      {notify === undefined ? "" : `Notify ${notify}. `}Everyone in Project channel can read your message.
    </p>
  );
}
