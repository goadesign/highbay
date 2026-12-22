// ProjectChannelAudience says, before the person sends, that everyone in
// Project channel can read their message. Every message the person sends from
// Highbay posts there, whichever agent it notifies.
export function ProjectChannelAudience({ id, notify }: {
  // id names this notice as the description of the field the person writes
  // the message in, or of the button that sends it, so the notice is read
  // out when that control takes focus.
  id: string;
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
