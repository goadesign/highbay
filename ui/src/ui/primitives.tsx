// Native controls use a closed set of workspace variants and keep browser input behavior.
import React from "react";

type ButtonProps = Omit<React.ComponentPropsWithRef<"button">, "className" | "children"> & {
  variant?: "default" | "primary" | "secondary" | "ghost" | "step";
  // busy marks the pressed action while its reply is outstanding: the button
  // keeps focus, reads as busy and unavailable, and ignores every press,
  // including a form's submit.
  busy?: boolean;
} & (
  // busyLabel replaces the button's label while busy, such as "Stopping…"
  // for "Stop migration". The button stays as wide as the wider of the two
  // labels, so nothing beside it moves under the pointer when the label
  // changes.
  | { busyLabel: string; children: string }
  | { busyLabel?: undefined; children?: React.ReactNode }
);

// Button renders an action. The primary variant identifies the action that advances the view.
export function Button(props: ButtonProps) {
  const { variant = "default", type = "button", busy = false, busyLabel, children, onClick, ...button } = props;
  // The label not shown is kept, invisible and unnamed, in the same column:
  // the stylesheet renders data-reserve beneath the shown label at no height.
  const label = props.busyLabel === undefined ? children : (
    <span className="ui-button-label" data-reserve={busy ? props.children : busyLabel}>
      {busy ? busyLabel : props.children}
    </span>
  );
  return (
    <button className="ui-button" type={type} data-variant={variant}
      data-primary-action={variant === "primary" ? "true" : undefined}
      aria-disabled={busy || undefined} aria-busy={busy || undefined}
      onClick={busy ? (event) => event.preventDefault() : onClick} {...button}>{label}</button>
  );
}

interface LinkButtonProps extends Omit<React.ComponentPropsWithRef<"button">, "className"> {
  variant?: "navigation" | "text" | "quiet";
}

// LinkButton opens a view or an inline disclosure while retaining button semantics.
export function LinkButton({ variant = "navigation", ...props }: LinkButtonProps) {
  return <button className="ui-link-button" type="button" data-variant={variant} {...props} />;
}

interface BadgeProps extends Omit<React.ComponentPropsWithRef<"span">, "className"> {
  variant?: "default" | "accent" | "success" | "warning" | "destructive" | "outline";
}

// Badge marks a status without inventing a control or removing its accessible label.
export function Badge({ variant = "default", ...props }: BadgeProps) {
  return <span className="ui-badge" data-variant={variant} {...props} />;
}

interface AlertProps extends Omit<React.ComponentPropsWithRef<"div">, "className"> {
  variant?: "default" | "warning" | "destructive";
}

// Alert groups a status message and any available recovery action.
export function Alert({ variant = "default", ...props }: AlertProps) {
  return <div className="ui-alert" data-variant={variant} {...props} />;
}

// FileInput opens the native file picker and returns its selected files through onChange.
export function FileInput(props: Omit<React.ComponentPropsWithRef<"input">, "className" | "type">) {
  return <input type="file" {...props} />;
}

// Textarea keeps native editing, labeling, and keyboard behavior with workspace field styling.
export function Textarea(props: Omit<React.ComponentPropsWithRef<"textarea">, "className">) {
  return <textarea className="ui-textarea" {...props} />;
}

// TextInput edits a single text value with its ordinary browser controls.
export function TextInput({ type = "text", ...props }: Omit<React.ComponentPropsWithRef<"input">, "className" | "type"> & {
  type?: "text" | "search";
}) {
  return <input className="ui-text-input" type={type} {...props} />;
}

// Checkbox changes an explicitly labeled boolean choice.
export function Checkbox(props: Omit<React.ComponentPropsWithRef<"input">, "className" | "type">) {
  return <input className="ui-checkbox" type="checkbox" {...props} />;
}

const externalBranchRecoveryURL =
  "https://github.com/goadesign/highbay/blob/main/docs/REFERENCE.md#external-branch-recovery";

// ExternalBranchRecoveryLink opens the Reference section explaining how to free
// a reserved build branch held by an external working copy (starting with the
// locked and unknown-owner stop condition).
export function ExternalBranchRecoveryLink() {
  return (
    <a className="adoption-policies" href={externalBranchRecoveryURL}
      target="_blank" rel="noopener noreferrer">
      How to free the branch
    </a>
  );
}
