// Radix supplies the project's menu keyboard navigation and focus return.
import React from "react";
import { DropdownMenu as Menu } from "radix-ui";
import { useDialogPortalContainer } from "./dialog";

// DropdownMenu displays actions and can open a follow-up after focus returns to its trigger.
export function DropdownMenu({ label, trigger, children, disabled, onClosed }: {
  label: string;
  trigger: React.ReactNode;
  children: React.ReactNode;
  disabled?: boolean;
  onClosed?: () => void;
}) {
  const portalContainer = useDialogPortalContainer();
  return (
    <Menu.Root modal={false}>
      <Menu.Trigger className="workspace-link" aria-label={label} title={label} disabled={disabled}>{trigger}</Menu.Trigger>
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
export function DropdownItem({ children, onSelect, disabled }: {
  children: React.ReactNode;
  onSelect: () => void;
  disabled?: boolean;
}) {
  return <Menu.Item className="workspace-option" onSelect={onSelect} disabled={disabled}>{children}</Menu.Item>;
}
