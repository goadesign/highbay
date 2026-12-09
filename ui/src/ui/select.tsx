// Themed Radix Select keeps keyboard navigation, viewport collision handling,
// and consistent light/dark design tokens across every single-value picker.
import React from "react";
import { Select as Primitive } from "radix-ui";
import { useDialogPortalContainer } from "./dialog";
import { DockTabActive } from "./dock";
import { Icon } from "./icon";

const EMPTY_VALUE = "__highbay_empty__";

// SelectOption describes one selectable choice inside Select.
export interface SelectOption {
  value: string;
  label: string;
  detail?: string;
  disabled?: boolean;
}

interface SelectProps {
  id?: string;
  triggerRef?: React.Ref<HTMLButtonElement>;
  value: string;
  options: readonly SelectOption[];
  onValueChange: (value: string) => void;
  onCloseAutoFocus?: (event: Event) => void;
  disabled?: boolean;
  size?: "default" | "sm";
  "aria-label"?: string;
  "aria-labelledby"?: string;
  "aria-describedby"?: string;
}

function encodeValue(value: string): string {
  return value === "" ? EMPTY_VALUE : value;
}

function decodeValue(value: string): string {
  return value === EMPTY_VALUE ? "" : value;
}

// Select renders a themed combobox trigger and portaled top-layer option list.
export function Select({
  id, triggerRef, value, options, onValueChange, onCloseAutoFocus, disabled, size = "default", ...aria
}: SelectProps) {
  const portalContainer = useDialogPortalContainer();
  const active = React.useContext(DockTabActive);
  const [open, setOpen] = React.useState(false);
  React.useEffect(() => {
    if (!active) setOpen(false);
  }, [active]);
  const selected = options.find((option) => option.value === value) ?? options[0];
  return (
    <Primitive.Root
      value={encodeValue(value)}
      disabled={disabled || !active}
      open={active && open}
      onOpenChange={setOpen}
      onValueChange={(next) => onValueChange(decodeValue(next))}
    >
      <Primitive.Trigger
        ref={triggerRef}
        id={id}
        className="ui-select"
        data-size={size}
        aria-label={aria["aria-label"]}
        aria-labelledby={aria["aria-labelledby"]}
        aria-describedby={aria["aria-describedby"]}
      >
        <span className="ui-select-value">
          <Primitive.Value>{selected?.label ?? ""}</Primitive.Value>
        </span>
        <Primitive.Icon className="ui-select-icon">
          <Icon name="caret" />
        </Primitive.Icon>
      </Primitive.Trigger>
      <Primitive.Portal container={portalContainer}>
        <Primitive.Content
          className="ui-select-content"
          position="popper"
          sideOffset={5}
          collisionPadding={12}
          onCloseAutoFocus={(event) => {
            if (!active) event.preventDefault();
            onCloseAutoFocus?.(event);
          }}
        >
          <Primitive.Viewport className="ui-select-viewport">
            {options.map((option) => (
              <Primitive.Item
                key={encodeValue(option.value)}
                value={encodeValue(option.value)}
                disabled={option.disabled}
                className="ui-select-item"
              >
                <span className="ui-select-item-copy">
                  <Primitive.ItemText>{option.label}</Primitive.ItemText>
                  {option.detail === undefined ? null : (
                    <span className="ui-select-item-detail">{option.detail}</span>
                  )}
                </span>
                <Primitive.ItemIndicator className="ui-select-check">
                  <Icon name="check" />
                </Primitive.ItemIndicator>
              </Primitive.Item>
            ))}
          </Primitive.Viewport>
        </Primitive.Content>
      </Primitive.Portal>
    </Primitive.Root>
  );
}
