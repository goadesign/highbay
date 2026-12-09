// The launch settings popover uses Radix for focus return and dismissal.
import React from "react";
import { Popover as Primitive } from "radix-ui";
import { useDialogPortalContainer } from "./dialog";
import { Icon } from "./icon";
import { Button } from "./primitives";

// Popover opens nearby settings with a named button and keeps them in keyboard reach.
export function Popover({ label, triggerRef, onCloseAutoFocus, children }: {
  label: string;
  triggerRef?: React.Ref<HTMLButtonElement>;
  onCloseAutoFocus?: (event: Event) => void;
  children: React.ReactNode;
}) {
  const portalContainer = useDialogPortalContainer();
  return (
    <Primitive.Root>
      <Primitive.Trigger asChild>
        <Button ref={triggerRef} variant="ghost">{label} <Icon name="caret" /></Button>
      </Primitive.Trigger>
      <Primitive.Portal container={portalContainer}>
        <Primitive.Content className="ui-popover" aria-label={label} align="start" sideOffset={8} collisionPadding={12}
          onCloseAutoFocus={onCloseAutoFocus}>
          {children}
        </Primitive.Content>
      </Primitive.Portal>
    </Primitive.Root>
  );
}
