// Radix supplies the project's menu keyboard navigation and focus return.
import React from "react";
import { DropdownMenu as Menu } from "radix-ui";
import { useDialogPortalContainer } from "./dialog";

// DropdownMenu displays actions and can open a follow-up after focus returns to its trigger.
export function DropdownMenu({ label, trigger, children, onClosed }: {
  label: string;
  trigger: React.ReactNode;
  children: React.ReactNode;
  onClosed?: () => void;
}) {
  const portalContainer = useDialogPortalContainer();
  return (
    <Menu.Root modal={false}>
      <Menu.Trigger className="workspace-link" aria-label={label}>{trigger}</Menu.Trigger>
      <Menu.Portal container={portalContainer}>
        <Menu.Content className="workspace-options-panel" sideOffset={5} align="end"
          onCloseAutoFocus={onClosed === undefined ? undefined : () => queueMicrotask(onClosed)}>
          {children}
        </Menu.Content>
      </Menu.Portal>
    </Menu.Root>
  );
}

// DropdownItem invokes an action and lets the menu restore focus to the trigger.
export function DropdownItem({ children, onSelect }: { children: React.ReactNode; onSelect: () => void }) {
  return <Menu.Item className="workspace-option" onSelect={onSelect}>{children}</Menu.Item>;
}
