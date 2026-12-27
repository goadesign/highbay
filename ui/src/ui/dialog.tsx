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
// ModalDialog closes or unmounts. It returns null whenever focus already moved
// to an available element outside the closing dialog.
export function resolveDialogReturnFocus(input: {
  active: Element | null;
  body: Element | null;
  documentElement: Element | null;
  dialog: Node | null;
  opener: HTMLElement | null;
  fallback?: () => HTMLElement | null;
}): HTMLElement | null {
  const { active, body, documentElement, dialog, opener, fallback } = input;
  const focusLost = active === body || active === documentElement ||
    !isAvailableFocusTarget(active) || (dialog !== null && dialog.contains(active));
  if (!focusLost) return null;
  const target = isAvailableFocusTarget(opener) ? opener : fallback?.();
  return isAvailableFocusTarget(target) ? target : null;
}

// restoreDialogReturnFocus checks whether a connected opener accepted focus.
// If a resize hid it, recover only while the page still has no newer focus.
export function restoreDialogReturnFocus(
  doc: Document,
  dialog: Node | null,
  opener: HTMLElement | null,
  fallback?: () => HTMLElement | null,
) {
  const input = {
    active: doc.activeElement,
    body: doc.body,
    documentElement: doc.documentElement,
    dialog,
    opener,
    fallback,
  };
  const target = resolveDialogReturnFocus(input);
  if (target === null) return;
  target.focus();
  if (target === opener && doc.activeElement !== opener) {
    const alternate = resolveDialogReturnFocus({ ...input, active: doc.activeElement, opener: null });
    if (alternate !== opener) alternate?.focus();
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
  const wasOpenRef = useRef(false);
  const openerRef = useRef<HTMLElement | null>(null);
  const onCloseRef = useRef(onClose);
  const returnFocusToRef = useRef(returnFocusTo);
  onCloseRef.current = onClose;
  returnFocusToRef.current = returnFocusTo;

  const restoreFocus = (dialog: HTMLDialogElement | null) => {
    if (!wasOpenRef.current) return;
    wasOpenRef.current = false;
    const opener = openerRef.current;
    openerRef.current = null;
    if (typeof document === "undefined") return;
    restoreDialogReturnFocus(document, dialog, opener, returnFocusToRef.current);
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
        openerRef.current = opener ?? (active instanceof HTMLElement && !dialog.contains(active) ? active : null);
        wasOpenRef.current = true;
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
        if (typeof dialog.close === "function") {
          dialog.close();
        } else {
          dialog.removeAttribute("open");
        }
      }
      restoreFocus(dialog);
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
      if (!dismissible || dialog.querySelector("[data-radix-popper-content-wrapper]") !== null) {
        event.preventDefault();
        return;
      }
      // Notify React synchronously on Escape so reopening the same dialog
      // immediately afterward cannot be wiped out by the queued close event.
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

// isAvailableFocusTarget excludes controls left mounted by hidden or inert panels.
function isAvailableFocusTarget(element: Element | null | undefined): element is Element {
  return element?.isConnected === true && element.closest("[hidden], [inert]") === null;
}
