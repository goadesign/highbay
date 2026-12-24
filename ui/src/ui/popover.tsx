// Popovers use Radix for positioning, focus, and dismissal.
import React from "react";
import { Popover as Primitive } from "radix-ui";
import { useDialogPortalContainer } from "./dialog";
import { Icon } from "./icon";
import { Button } from "./primitives";

// Popover opens nearby settings with a named button and keeps them in keyboard reach.
export function Popover({
  label, triggerRef, open, onOpenChange, onOpenAutoFocus, onCloseAutoFocus, triggerVariant = "ghost", align = "start", children,
}: {
  label: string;
  triggerVariant?: "ghost" | "secondary";
  align?: "start" | "end";
  triggerRef?: React.Ref<HTMLButtonElement>;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  onOpenAutoFocus?: (event: Event) => void;
  onCloseAutoFocus?: (event: Event) => void;
  children: React.ReactNode;
}) {
  const portalContainer = useDialogPortalContainer();
  return (
    <Primitive.Root open={open} onOpenChange={onOpenChange}>
      <Primitive.Trigger asChild>
        <Button ref={triggerRef} variant={triggerVariant}>{label} <Icon name="caret" /></Button>
      </Primitive.Trigger>
      <Primitive.Portal container={portalContainer}>
        <Primitive.Content className="ui-popover" aria-label={label} align={align} sideOffset={8} collisionPadding={12}
          onOpenAutoFocus={onOpenAutoFocus} onCloseAutoFocus={onCloseAutoFocus}>
          {children}
        </Primitive.Content>
      </Primitive.Portal>
    </Primitive.Root>
  );
}

// EditorSuggestions positions a list above its editor outside scrollable panes.
// The editor keeps focus so typing, selection, and keyboard navigation continue.
export function EditorSuggestions({ open, editor, onDismiss, list, children }: {
  open: boolean;
  editor: React.RefObject<HTMLElement | null>;
  onDismiss: () => void;
  list: React.ReactElement;
  children: React.ReactElement;
}) {
  const dialog = useDialogPortalContainer();
  const portalContainer = dialog ?? editor.current?.ownerDocument.body;
  return (
    <Primitive.Root open={open} onOpenChange={(next) => { if (!next) onDismiss(); }}>
      <Primitive.Anchor asChild>{children}</Primitive.Anchor>
      {open ? (
        <Primitive.Portal container={portalContainer}>
          <Primitive.Content asChild side="top" align="start" sideOffset={6} collisionPadding={12}
            hideWhenDetached
            onOpenAutoFocus={(event) => event.preventDefault()}
            onCloseAutoFocus={(event) => event.preventDefault()}
            onInteractOutside={(event) => {
              if (event.target === editor.current) event.preventDefault();
            }}>
            {list}
          </Primitive.Content>
        </Primitive.Portal>
      ) : null}
    </Primitive.Root>
  );
}
