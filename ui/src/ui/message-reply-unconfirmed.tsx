import React from "react";
import { Alert, Button, LinkButton } from "./primitives";

// MessageReplyUnconfirmed lets a person check Project channel while keeping
// the original composer and its draft available.
export function MessageReplyUnconfirmed({ action, onAction }: {
  action: "open-channel" | "refresh";
  onAction: (opener: HTMLButtonElement) => void;
}) {
  return <Alert variant="warning">
    <p role="status">Highbay didn’t get a reply. Your message may already have been sent.</p>
    {action === "refresh"
      ? <Button variant="secondary" onClick={(event) => onAction(event.currentTarget)}>Refresh</Button>
      : <LinkButton variant="text" onClick={(event) => onAction(event.currentTarget)}>Open Project channel</LinkButton>}
  </Alert>;
}
