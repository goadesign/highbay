// The launch settings popover uses Radix for focus return and dismissal.
import React from "react";
import { Popover as Primitive } from "radix-ui";

// Popover opens nearby settings with a named button and keeps them in keyboard reach.
export function Popover({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Primitive.Root>
      <Primitive.Trigger className="ui-popover-trigger">{label}</Primitive.Trigger>
      <Primitive.Portal>
        <Primitive.Content className="ui-popover" align="start" sideOffset={8} collisionPadding={12}>
          {children}
        </Primitive.Content>
      </Primitive.Portal>
    </Primitive.Root>
  );
}
