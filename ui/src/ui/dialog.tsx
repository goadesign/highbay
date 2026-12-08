// modal-dialog.tsx wraps the native HTML <dialog> element opened via
// .showModal() so blocking confirmations and side sheets inherit native
// top-layer stacking, Escape handling, inert background focus, and accessible
// modal semantics without manual focus-trap scripts or body scroll hacks.

import React, { createContext, useContext, useEffect, useRef, useState } from "react";
import { Button } from "./primitives";

const DialogPortalContext = createContext<HTMLDialogElement | undefined>(undefined);

// useDialogPortalContainer returns the enclosing native <dialog> element when
// rendered inside ModalDialog so Radix portals stay inside the modal top layer.
export function useDialogPortalContainer(): HTMLDialogElement | undefined {
  return useContext(DialogPortalContext);
}

// ModalDialogProps configures a native modal <dialog>.
export interface ModalDialogProps {
  id: string;
  open: boolean;
  title: string;
  description?: string;
  variant?: "center" | "sheet";
  dismissible?: boolean;
  onClose: () => void;
  children: React.ReactNode;
  footer?: React.ReactNode;
}

// ModalDialog synchronizes React open state with HTMLDialogElement.showModal()
// and falls back to the open attribute only in DOM test shims lacking showModal.
export function ModalDialog({
  id,
  open,
  title,
  description,
  variant = "center",
  dismissible = true,
  onClose,
  children,
  footer,
}: ModalDialogProps) {
  const dialogRef = useRef<HTMLDialogElement | null>(null);
  const [portalContainer, setPortalContainer] = useState<HTMLDialogElement>();
  const pressedOutsideRef = useRef(false);
  const notifiedCloseRef = useRef(true);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    const dialog = dialogRef.current;
    if (dialog === null) {
      return;
    }
    if (open) {
      if (!dialog.open) {
        pressedOutsideRef.current = false;
        if (typeof dialog.showModal === "function") {
          try {
            dialog.showModal();
          } catch {
            dialog.setAttribute("open", "");
          }
        } else {
          dialog.setAttribute("open", "");
        }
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
    }
  });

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

  return (
    <dialog
      ref={(node) => {
        dialogRef.current = node;
        setPortalContainer(node ?? undefined);
      }}
      id={id}
      className="highbay-modal"
      data-variant={variant}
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
              <h1 id={titleId} className="highbay-modal-title">
                {title}
              </h1>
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
          <div className="highbay-modal-body">{children}</div>
          {footer !== undefined ? <div className="highbay-modal-footer">{footer}</div> : null}
        </div>
      </DialogPortalContext.Provider>
    </dialog>
  );
}
