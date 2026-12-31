// modal-dialog.tsx wraps the native HTML <dialog> element opened via
// .showModal() so blocking confirmations and side sheets inherit native
// top-layer stacking, Escape handling, inert background focus, and accessible
// modal semantics without manual focus-trap scripts or body scroll hacks.

import React, { createContext, useContext, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Button, type ActionAvailability } from "./primitives";
import { WorkspaceRecoveryContent, WorkspaceReloadContext } from "./workspace-recovery";

const DialogPortalContext = createContext<HTMLDialogElement | undefined>(undefined);

// useDialogPortalContainer returns the enclosing native <dialog> element when
// rendered inside ModalDialog so Radix portals stay inside the modal top layer.
export function useDialogPortalContainer(): HTMLDialogElement | undefined {
  return useContext(DialogPortalContext);
}

// isBehindDialog reports whether an open dialog covers this element, so Escape
// belongs to that dialog. An element inside every open dialog isn't covered:
// it can use Escape before the dialog closes.
export function isBehindDialog(element: Element | null): boolean {
  return Array.from(document.querySelectorAll("dialog[open]")).some((dialog) => !dialog.contains(element));
}

// ModalDialogProps configures a native modal <dialog>. bodyRef lets a host
// preserve the body's reading position when it swaps between related views
// inside the same dialog. headingRef lets it focus the title before replacing
// a focused control.
export interface ModalDialogProps {
  id: string;
  open: boolean;
  title: string;
  description?: string;
  variant?: "center" | "sheet";
  dismissible?: boolean;
  initialFocus?: React.RefObject<HTMLElement | null>;
  opener?: HTMLElement;
  returnFocusTo?: () => HTMLElement | null;
  onClose: () => void;
  // availability lets action-bearing dialogs explain why their controls pause
  // while the page reconnects, since the modal backdrop dims page notices.
  availability?: ActionAvailability;
  children: React.ReactNode;
  footer?: React.ReactNode;
  bodyRef?: React.Ref<HTMLDivElement>;
  headingRef?: React.Ref<HTMLHeadingElement>;
}

// resolveDialogReturnFocus decides which element should receive focus after
// a dialog closes or unmounts. A browser return to the element that held
// focus before opening still leaves the opener or fallback to be restored.
export function resolveDialogReturnFocus(input: {
  active: Element | null;
  body: Element | null;
  documentElement: Element | null;
  dialog: Node | null;
  opener: HTMLElement | null;
  fallback?: () => HTMLElement | null;
  nativeReturn?: Element | null;
}): HTMLElement | null {
  const { active, body, documentElement, dialog, opener, fallback, nativeReturn } = input;
  const focusLost = active === nativeReturn || !isUsableFocusTarget(active, body, documentElement) ||
    (dialog !== null && dialog.contains(active));
  if (!focusLost) return null;
  const target = isUsableFocusTarget(opener, body, documentElement) ? opener : fallback?.();
  return isUsableFocusTarget(target, body, documentElement) ? target : null;
}

// restoreDialogReturnFocus checks whether a connected opener accepted focus.
// Let focus reveal the target when it is outside its scroll area. If the
// opener cannot take focus, try the fallback while no newer focus has arrived.
export function restoreDialogReturnFocus(
  doc: Document,
  dialog: Node | null,
  opener: HTMLElement | null,
  fallback?: () => HTMLElement | null,
  nativeReturn?: Element | null,
) {
  const input = {
    active: doc.activeElement,
    body: doc.body,
    documentElement: doc.documentElement,
    dialog,
    opener,
    fallback,
    nativeReturn,
  };
  const target = resolveDialogReturnFocus(input);
  if (target === null) return;
  if (target === doc.activeElement) {
    // Native dialog close can focus the opener without scrolling it into view.
    if (target === nativeReturn) target.scrollIntoView({ block: "nearest", inline: "nearest" });
    return;
  }
  target.focus();
  if (target === opener && doc.activeElement !== opener) {
    const alternate = resolveDialogReturnFocus({ ...input, active: doc.activeElement, opener: null });
    if (alternate !== opener && alternate !== doc.activeElement) alternate?.focus();
  }
}

// ModalDialog synchronizes React open state with HTMLDialogElement.showModal(),
// portals to document.body in the browser so ancestor page heading, layout, and
// visibility rules never inherit into modal dialogs, and falls back to inline
// markup and the open attribute only when document or showModal is absent.
export function ModalDialog({
  id,
  open,
  title,
  description,
  variant = "center",
  dismissible = true,
  initialFocus,
  opener,
  returnFocusTo,
  onClose,
  availability,
  children,
  footer,
  bodyRef,
  headingRef,
}: ModalDialogProps) {
  const dialogRef = useRef<HTMLDialogElement | null>(null);
  const [portalContainer, setPortalContainer] = useState<HTMLDialogElement>();
  const pressedOutsideRef = useRef(false);
  const reload = useContext(WorkspaceReloadContext);
  const notifiedCloseRef = useRef(true);
  const openingFocusRef = useRef<{ opener: HTMLElement | null; nativeReturn: Element | null } | null>(null);
  const onCloseRef = useRef(onClose);
  const returnFocusToRef = useRef(returnFocusTo);
  onCloseRef.current = onClose;
  returnFocusToRef.current = returnFocusTo;

  const restoreFocus = (dialog: HTMLDialogElement | null, closedWithFocusInside = false) => {
    const opening = openingFocusRef.current;
    if (opening === null) return;
    openingFocusRef.current = null;
    if (typeof document === "undefined") return;
    // The browser can return to its previous element during a native close
    // that started with focus inside the dialog.
    const nativeReturn = closedWithFocusInside ? opening.nativeReturn : undefined;
    restoreDialogReturnFocus(document, dialog, opening.opener, returnFocusToRef.current, nativeReturn);
  };

  const closeDialog = (dialog: HTMLDialogElement) => {
    const hadFocus = dialog.contains(dialog.ownerDocument.activeElement);
    if (typeof dialog.close === "function") {
      dialog.close();
    } else {
      dialog.removeAttribute("open");
    }
    restoreFocus(dialog, hadFocus);
  };

  useEffect(() => {
    const dialog = dialogRef.current;
    if (dialog === null) {
      return;
    }
    if (open) {
      if (!dialog.open) {
        pressedOutsideRef.current = false;
        const active = document.activeElement;
        openingFocusRef.current = {
          opener: opener ?? (active instanceof HTMLElement && !dialog.contains(active) ? active : null),
          nativeReturn: active,
        };
        if (typeof dialog.showModal === "function") {
          try {
            dialog.showModal();
          } catch {
            dialog.setAttribute("open", "");
          }
        } else {
          dialog.setAttribute("open", "");
        }
        initialFocus?.current?.focus({ preventScroll: true });
        notifiedCloseRef.current = false;
      }
    } else {
      pressedOutsideRef.current = false;
      notifiedCloseRef.current = true;
      if (dialog.open) {
        closeDialog(dialog);
      } else {
        restoreFocus(dialog);
      }
    }
  });

  useEffect(() => () => {
    restoreFocus(dialogRef.current);
  }, []);

  useEffect(() => {
    const dialog = dialogRef.current;
    if (dialog === null) {
      return;
    }
    const notifyClose = () => {
      if (notifiedCloseRef.current) return;
      notifiedCloseRef.current = true;
      onCloseRef.current();
    };
    const handleClose = () => {
      dialog.returnValue = "";
      // A queued close event from an earlier Escape or dialog.close() may
      // arrive after the dialog was already dismissed or reopened.
      if (dialog.open) return;
      notifyClose();
      restoreFocus(dialog);
    };
    const handleCancel = (event: Event) => {
      event.preventDefault();
      if (!dismissible || dialog.querySelector("[data-radix-popper-content-wrapper]") !== null) return;
      // Close and notify during Escape so focus settles before the queued
      // close event and the caller can reopen the same dialog immediately.
      closeDialog(dialog);
      notifyClose();
    };
    dialog.addEventListener("close", handleClose);
    dialog.addEventListener("cancel", handleCancel);
    return () => {
      dialog.removeEventListener("close", handleClose);
      dialog.removeEventListener("cancel", handleCancel);
    };
  }, [dismissible]);

  const titleId = id + "-title";
  const descId = description !== undefined ? id + "-desc" : undefined;

  function eventOutsideDialog(event: React.PointerEvent<HTMLDialogElement>): boolean {
    if (event.target !== dialogRef.current) {
      return false;
    }
    const rect = dialogRef.current.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      return false;
    }
    return (
      event.clientX < rect.left ||
      event.clientX > rect.right ||
      event.clientY < rect.top ||
      event.clientY > rect.bottom
    );
  }

  const dialog = (
    <dialog
      ref={(node) => {
        dialogRef.current = node;
        setPortalContainer(node ?? undefined);
      }}
      id={id}
      className="highbay-modal"
      data-variant={variant}
      data-closing={!open || undefined}
      inert={!open}
      aria-labelledby={titleId}
      aria-describedby={descId}
      onPointerDown={(event) => {
        pressedOutsideRef.current = dismissible && eventOutsideDialog(event);
      }}
      onPointerUp={(event) => {
        const shouldClose =
          dismissible && pressedOutsideRef.current && eventOutsideDialog(event);
        pressedOutsideRef.current = false;
        if (shouldClose) {
          onClose();
        }
      }}
    >
      <DialogPortalContext.Provider value={portalContainer}>
        <div className="highbay-modal-surface">
          <div className="highbay-modal-header">
            <div>
              <h2 ref={headingRef} id={titleId} className="highbay-modal-title"
                tabIndex={headingRef === undefined ? undefined : -1}>
                {title}
              </h2>
              {description !== undefined ? (
                <p id={descId} className="highbay-muted">
                  {description}
                </p>
              ) : null}
            </div>
            {dismissible ? (
              <Button
                id={id + "-close"}
                variant="ghost"
                aria-label={"Close " + title}
                onClick={onClose}
              >
                Close
              </Button>
            ) : null}
          </div>
          <div className="highbay-modal-body" ref={bodyRef}>{children}</div>
          {open && availability !== undefined && (availability === "reconnecting" || reload !== undefined) ? (
            <div className="highbay-modal-status" role="status">
              <WorkspaceRecoveryContent reconnecting={availability === "reconnecting"} reload={reload} />
            </div>
          ) : null}
          {footer !== undefined ? <div className="highbay-modal-footer">{footer}</div> : null}
        </div>
      </DialogPortalContext.Provider>
    </dialog>
  );
  return typeof document === "undefined" ? dialog : createPortal(dialog, document.body);
}

// isUsableFocusTarget accepts a connected focus target outside hidden, inert
// or disabled controls and excludes the document's body and root.
function isUsableFocusTarget<T extends Element>(
  element: T | null | undefined,
  body: Element | null,
  documentElement: Element | null,
): element is T {
  return element?.isConnected === true &&
    element !== body && element !== documentElement &&
    element.closest("[hidden], [inert]") === null && !element.matches(":disabled");
}
