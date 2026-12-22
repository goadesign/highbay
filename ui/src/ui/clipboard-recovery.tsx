// A refused clipboard write keeps the exact text available for manual copy.
import React, { useRef } from "react";
import { ModalDialog } from "./dialog";
import { Textarea } from "./primitives";

// writeClipboardText reports whether the browser accepted the write. Callers
// keep ownership of the text and decide how to recover when it cannot be written.
export async function writeClipboardText(text: string): Promise<boolean> {
  try {
    if (typeof navigator === "undefined" || typeof navigator.clipboard?.writeText !== "function") return false;
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

// canFocusCopyRecovery keeps a delayed refusal from interrupting another control.
// A pointer activation can leave focus where it was, and a disabled opener can
// temporarily release focus to the document while its request is in flight.
export function canFocusCopyRecovery(opener: HTMLElement, previousFocus: Element | null): boolean {
  const { activeElement, body } = opener.ownerDocument;
  return activeElement === opener || activeElement === previousFocus || activeElement === body;
}

// CopyRecoveryText keeps the original text in a native read-only field.
export function CopyRecoveryText({ label, describedBy, text, fieldRef }: {
  label: string;
  describedBy?: string;
  text: string;
  fieldRef: React.Ref<HTMLTextAreaElement>;
}) {
  return <Textarea ref={fieldRef} aria-label={label} aria-describedby={describedBy} value={text} readOnly spellCheck={false}
    rows={text.includes("\n") ? 7 : 2} onFocus={(event) => event.currentTarget.select()} />;
}

// CopyRecoveryDialog opens only after a requested write fails and returns
// focus to the control that started the request.
export function CopyRecoveryDialog({ id, title, label, text, opener, onClose }: {
  id: string;
  title: string;
  label: string;
  text: string | undefined;
  opener?: HTMLElement;
  onClose: () => void;
}) {
  const field = useRef<HTMLTextAreaElement>(null);
  return <ModalDialog id={id} open={text !== undefined} title={title}
    description="Clipboard access is unavailable. Copy the selected text."
    initialFocus={field} opener={opener} onClose={onClose}>
    {text === undefined ? null : <CopyRecoveryText label={label} text={text} fieldRef={field} />}
  </ModalDialog>;
}
