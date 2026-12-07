// Native controls use a closed set of workspace variants and keep browser input behavior.
import React from "react";

interface ButtonProps extends Omit<React.ComponentPropsWithRef<"button">, "className"> {
  variant?: "default" | "primary" | "secondary" | "ghost" | "step";
}

// Button renders an action. The primary variant identifies the action that advances the view.
export function Button({ variant = "default", type = "button", ...props }: ButtonProps) {
  return (
    <button className="ui-button" type={type} data-variant={variant}
      data-primary-action={variant === "primary" ? "true" : undefined} {...props} />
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

// Textarea keeps native editing, labeling, and keyboard behavior.
export function Textarea(props: Omit<React.ComponentPropsWithRef<"textarea">, "className">) {
  return <textarea {...props} />;
}

// Select keeps select and optgroup behavior native while applying the workspace field style.
export function Select(props: Omit<React.ComponentPropsWithRef<"select">, "className">) {
  return <select className="ui-select" {...props} />;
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
