// Themed Radix Select keeps keyboard navigation, viewport collision handling,
// and consistent light/dark design tokens across every single-value picker.
import React from "react";
import { Select as Primitive } from "radix-ui";
import { useDialogPortalContainer } from "./dialog";
import { DockTabActive } from "./dock";
import { Icon } from "./icon";
import { useOpenListOrder } from "./open-list-order";
import type { ActionAvailability } from "./primitives";

const EMPTY_VALUE = "__highbay_empty__";

// SelectOption describes one selectable choice inside Select.
export interface SelectOption {
  value: string;
  label: string;
  detail?: string;
  disabled?: boolean;
  group?: readonly [heading: string, subheading?: string];
}

interface SelectProps {
  id?: string;
  triggerRef?: React.Ref<HTMLButtonElement>;
  value: string;
  options: readonly SelectOption[];
  selectedLabel?: string;
  onValueChange: (value: string) => void;
  onCloseAutoFocus?: (event: Event) => void;
  disabled?: boolean;
  // availability keeps the trigger focusable and inert during reconnect while
  // reserving native disabled for lasting unavailability.
  availability?: ActionAvailability;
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
  id, triggerRef, value, options, selectedLabel, onValueChange, onCloseAutoFocus, disabled, availability = "available",
  size = "default", ...aria
}: SelectProps) {
  const portalContainer = useDialogPortalContainer();
  const active = React.useContext(DockTabActive);
  const [open, setOpen] = React.useState(false);
  const waiting = availability === "reconnecting";
  const rootDisabled = disabled === true || availability === "unavailable" || !active;
  const menuOpen = active && !waiting && open;
  const orderedOptions = useOpenListOrder(menuOpen, options, (option) => option.value);
  const groups = new Map<string | undefined, Map<string | undefined, SelectOption[]>>();
  for (const option of orderedOptions) {
    const [heading, subheading] = option.group ?? [];
    const sections = groups.get(heading) ?? new Map<string | undefined, SelectOption[]>();
    const items = sections.get(subheading) ?? [];
    items.push(option);
    sections.set(subheading, items);
    groups.set(heading, sections);
  }
  React.useEffect(() => {
    if (!active || waiting) setOpen(false);
  }, [active, waiting]);
  const selected = options.find((option) => option.value === value) ?? options[0];
  const renderOption = (option: SelectOption) => (
    <Primitive.Item key={encodeValue(option.value)} value={encodeValue(option.value)} disabled={option.disabled}
      className="ui-select-item">
      <span className="ui-select-item-copy">
        <Primitive.ItemText>{option.label}</Primitive.ItemText>
        {option.detail === undefined ? null : <span className="ui-select-item-detail">{option.detail}</span>}
      </span>
      <Primitive.ItemIndicator className="ui-select-check"><Icon name="check" /></Primitive.ItemIndicator>
    </Primitive.Item>
  );
  return (
    <Primitive.Root
      value={encodeValue(value)}
      disabled={rootDisabled}
      open={menuOpen}
      onOpenChange={(next) => { if (!waiting) setOpen(next); }}
      onValueChange={(next) => { if (!waiting) onValueChange(decodeValue(next)); }}
    >
      <Primitive.Trigger
        ref={triggerRef}
        id={id}
        className="ui-select"
        data-size={size}
        aria-disabled={waiting || undefined}
        data-waiting={waiting || undefined}
        aria-label={aria["aria-label"]}
        aria-labelledby={aria["aria-labelledby"]}
        aria-describedby={aria["aria-describedby"]}
      >
        <span className="ui-select-value">
          <Primitive.Value>{selectedLabel ?? selected?.label ?? ""}</Primitive.Value>
        </span>
        <Primitive.Icon className="ui-select-icon">
          <Icon name="caret" />
        </Primitive.Icon>
      </Primitive.Trigger>
      <Primitive.Portal container={portalContainer}>
        <Primitive.Content
          ref={attachSelectMenu}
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
            {Array.from(groups, ([heading, sections]) => {
              const items = Array.from(sections, ([subheading, options]) => subheading === undefined
                ? options.map(renderOption)
                : <Primitive.Group key={subheading}>
                    <Primitive.Label className="ui-select-group-label" data-subgroup="">{subheading}</Primitive.Label>
                    {options.map(renderOption)}
                  </Primitive.Group>);
              return heading === undefined ? items : (
                <Primitive.Group key={heading}>
                  <Primitive.Label className="ui-select-group-label">{heading}</Primitive.Label>
                  {items}
                </Primitive.Group>
              );
            })}
          </Primitive.Viewport>
          <span className="ui-select-scroll-cue" aria-hidden="true"><Icon name="caret" /></span>
        </Primitive.Content>
      </Primitive.Portal>
    </Primitive.Root>
  );
}

// The portaled menu owns its opening height. Growing upward to fit a new
// choice would move the rows the person is reading, so it scrolls instead.
function attachSelectMenu(menu: HTMLDivElement | null) {
  if (menu === null) return;
  const rows = menu.querySelector<HTMLElement>(".ui-select-viewport");
  if (rows === null) return;
  const updateScrollCue = () => {
    const overflow = rows.scrollHeight - rows.clientHeight;
    menu.toggleAttribute("data-more-below", Math.ceil(rows.scrollTop) < overflow);
  };
  const frame = requestAnimationFrame(() => {
    if (menu.clientHeight > 0) {
      menu.style.setProperty("--select-opening-height", getComputedStyle(menu).blockSize);
    }
    updateScrollCue();
  });
  const resize = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(updateScrollCue);
  resize?.observe(rows);
  const choices = new window.MutationObserver(updateScrollCue);
  choices.observe(rows, { childList: true, subtree: true, characterData: true });
  rows.addEventListener("scroll", updateScrollCue, { passive: true });
  return () => {
    cancelAnimationFrame(frame);
    resize?.disconnect();
    choices.disconnect();
    rows.removeEventListener("scroll", updateScrollCue);
    menu.style.removeProperty("--select-opening-height");
    menu.removeAttribute("data-more-below");
  };
}
