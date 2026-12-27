// Native controls use a closed set of workspace variants and keep browser input behavior.
import React from "react";

// ActionAvailability says whether an action is available now. "reconnecting"
// means the action is temporarily unavailable until the next fresh read
// succeeds (presses are ignored, never queued, and nothing runs automatically
// on recovery); "unavailable" means a lasting reason disables it.
export type ActionAvailability = "available" | "reconnecting" | "unavailable";

// RECONNECTING_NOTICE is the single wording shown when Highbay loses contact
// with the server, shared by the page banner and active modal dialogs.
export const RECONNECTING_NOTICE = {
  heading: "Reconnecting to Highbay…",
  detail: "Some actions are unavailable.",
} as const;

// ActionControl is what decides whether a native button acts: the action's
// availability, the person's own outstanding request, a caller's lasting
// restriction (disabled) and a caller's local reason to wait (aria-disabled).
interface ActionControl {
  availability?: ActionAvailability;
  busy?: boolean;
  disabled?: boolean;
  "aria-disabled"?: React.AriaAttributes["aria-disabled"];
  onClick?: React.MouseEventHandler<HTMLButtonElement>;
}

type ButtonProps = Omit<React.ComponentPropsWithRef<"button">, "className" | "children"> & {
  variant?: "default" | "primary" | "secondary" | "ghost" | "step";
  // busy marks the pressed action while its reply is outstanding: the button
  // keeps focus, reads as busy and unavailable, and ignores every press,
  // including a form's submit. It alone sets aria-busy.
  busy?: boolean;
  // availability says whether the action can run now. While the workspace
  // reconnects the button keeps focus, reads as unavailable and ignores every
  // press until a fresh read; a lasting reason disables it natively.
  availability?: ActionAvailability;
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
  const {
    variant = "default", type = "button", busy = false, busyLabel, availability, children,
    disabled, "aria-disabled": ariaDisabled, onClick, ...button
  } = props;
  // The label not shown is kept, invisible and unnamed, in the same column:
  // the stylesheet renders data-reserve beneath the shown label at no height.
  const label = props.busyLabel === undefined ? children : (
    <span className="ui-button-label" data-reserve={busy ? props.children : busyLabel}>
      {busy ? busyLabel : props.children}
    </span>
  );
  return (
    <button className="ui-button" type={type} data-variant={variant}
      data-primary-action={variant === "primary" ? "true" : undefined} {...button}
      {...actionControl({ availability, busy, disabled, "aria-disabled": ariaDisabled, onClick })}>{label}</button>
  );
}

// actionControl is the one mapping from ActionControl to a native button's
// attributes, used by Button and by the workspace bar's own Pause button. A
// lasting reason disables the button natively: the caller's disabled, or an
// unavailable action unless the button is busy with the person's own request,
// which often is what makes the action unavailable. A reconnect, the person's
// outstanding request or a caller's local reason keeps it focusable and
// announced unavailable, and every press, including the click a form's
// implicit submit sends to its default button, does nothing.
export function actionControl({
  availability = "available", busy = false, disabled, "aria-disabled": ariaDisabled, onClick,
}: ActionControl) {
  const waits = busy || availability === "reconnecting" || ariaDisabled === true || ariaDisabled === "true";
  return {
    disabled: disabled === true || (availability === "unavailable" && !busy),
    "aria-disabled": waits ? true : ariaDisabled,
    "aria-busy": busy || undefined,
    "data-waiting": availability === "reconnecting" || undefined,
    onClick: waits ? ignorePress : onClick,
  };
}

interface LinkButtonProps extends Omit<React.ComponentPropsWithRef<"button">, "className"> {
  variant?: "navigation" | "text" | "quiet";
  // availability keeps a link-styled action keyboard-focusable and inert while
  // Highbay reconnects, sharing actionControl with Button.
  availability?: ActionAvailability;
}

// LinkButton opens a view or an inline disclosure while retaining button semantics.
export function LinkButton({
  variant = "navigation", availability, disabled, "aria-disabled": ariaDisabled, onClick, ...props
}: LinkButtonProps) {
  return (
    <button
      className="ui-link-button"
      type="button"
      data-variant={variant}
      {...props}
      {...actionControl({ availability, disabled, "aria-disabled": ariaDisabled, onClick })}
    />
  );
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

// Checkbox changes an explicitly labeled boolean choice. When availability is
// "reconnecting", it stays keyboard-focusable, announces unavailable, and
// ignores activation until a fresh read succeeds.
export function Checkbox({
  availability = "available", disabled, "aria-disabled": ariaDisabled, onClick, onChange, ...props
}: Omit<React.ComponentPropsWithRef<"input">, "className" | "type"> & {
  availability?: ActionAvailability;
}) {
  const waiting = availability === "reconnecting";
  return (
    <input
      className="ui-checkbox"
      type="checkbox"
      disabled={disabled === true || availability === "unavailable"}
      aria-disabled={waiting ? true : ariaDisabled}
      data-waiting={waiting || undefined}
      onClick={waiting ? (event) => event.preventDefault() : onClick}
      onChange={waiting ? (event) => event.preventDefault() : onChange}
      {...props}
    />
  );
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

// ignorePress stops a press on a button that waits, including a form's submit.
function ignorePress(event: React.MouseEvent<HTMLButtonElement>) {
  event.preventDefault();
}
