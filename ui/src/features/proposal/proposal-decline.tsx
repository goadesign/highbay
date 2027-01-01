import React, { useLayoutEffect, useRef, useState } from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import { replyUnconfirmed, type Outcome } from "../../transport";
import { Alert, Button, ModalDialog, type ActionAvailability } from "../../ui";

export type DeclineReply = "saved" | "waiting" | "changed" | "unreadable";

export interface DeclineProposal {
  run: (next: WorkspaceAddress) => Promise<Outcome<unknown> | undefined>;
  check: (next: WorkspaceAddress) => Promise<DeclineReply>;
  next: WorkspaceAddress;
}

// useDeclineProposal keeps an unconfirmed decline on the proposal it targeted.
export function useDeclineProposal(
  decline: DeclineProposal | undefined, key: string, replacingBuild: boolean, openUpdates: boolean,
  availability: ActionAvailability, writes: ActionAvailability,
) {
  const [confirming, setConfirming] = useState(false);
  const [reply, setReply] = useState<{ key: string; state: Exclude<DeclineReply, "saved"> | "unconfirmed" | "checking" }>();
  const visible = reply?.key === key ? reply.state : undefined;
  const canDecline = decline !== undefined && (visible === undefined || visible === "waiting");
  const label = replacingBuild ? "Discard update" : "Decline proposal";
  const declineButton = useRef<HTMLButtonElement>(null);
  const checkButton = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (visible === "unconfirmed" && document.activeElement === document.body) checkButton.current?.focus({ preventScroll: true });
    if (visible === "waiting" && document.activeElement === document.body) declineButton.current?.focus({ preventScroll: true });
  }, [visible]);

  async function send() {
    if (decline === undefined || !canDecline) return;
    setConfirming(false);
    setReply(undefined);
    const result = await decline.run(decline.next);
    if (result !== undefined && !result.ok && replyUnconfirmed(result)) setReply({ key, state: "unconfirmed" });
  }
  async function check() {
    if (decline === undefined || visible === "checking") return;
    setReply({ key, state: "checking" });
    const state = await decline.check(decline.next);
    setReply(state === "saved" ? undefined : { key, state });
  }

  const action = canDecline ? <Button ref={declineButton} variant="ghost" availability={writes} onClick={() => setConfirming(true)}>{label}</Button> : undefined;
  const dialog = <ModalDialog id="workspace-decline-proposal" open={confirming && canDecline}
    title={replacingBuild ? "Discard this update?" : "Decline this proposal?"} availability={availability}
    onClose={() => setConfirming(false)} footer={<Button variant="primary" availability={writes} onClick={() => void send()}>{label}</Button>}>
    <p>{openUpdates
      ? "Your agreed design stays in place. Work based on newer proposals stops. Change requests and work on the agreed design stay open. History keeps what you submitted."
      : "Continue with the design you already agreed to."}</p>
  </ModalDialog>;
  const notice = visible === undefined ? undefined : visible === "waiting" ? <p role="status">{replacingBuild ? "This update is still waiting." : "This proposal is still waiting."}</p>
    : visible === "changed" ? <p role="status">The proposal changed. Review the current design.</p> : <Alert variant="warning">
      <p role="status">{replacingBuild
        ? visible === "unreadable" ? "Still couldn’t check whether this update was discarded." : "Highbay didn’t get a reply. This update may already have been discarded."
        : visible === "unreadable" ? "Still couldn’t check whether the proposal was declined." : "Highbay didn’t get a reply. This proposal may already have been declined."}</p>
      {decline === undefined ? null : <Button ref={checkButton} variant="secondary" availability={availability}
        busy={visible === "checking"} busyLabel="Checking…" onClick={() => void check()}>{replacingBuild ? "Check update" : "Check proposal"}</Button>}
    </Alert>;
  return { action, dialog, notice };
}
