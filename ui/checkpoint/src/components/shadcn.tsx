// Package shadcn provides accessible, composable shadcn/ui React components
// tailored for the Highbay Architecture Workspace.

import React from "react";

export interface CardProps extends React.HTMLAttributes<HTMLDivElement> {
  children?: React.ReactNode;
}

// Card renders a bordered shadcn/ui surface container.
export function Card({ className = "", children, ...rest }: CardProps) {
  const cls = ["shadcn-card", className].filter(Boolean).join(" ");
  return (
    <div className={cls} {...rest}>
      {children}
    </div>
  );
}

// CardHeader renders the top heading block of a Card.
export function CardHeader({ className = "", children, ...rest }: CardProps) {
  const cls = ["shadcn-card-header", className].filter(Boolean).join(" ");
  return (
    <div className={cls} {...rest}>
      {children}
    </div>
  );
}

// CardTitle renders the primary heading inside a CardHeader.
export function CardTitle({ className = "", children, ...rest }: React.HTMLAttributes<HTMLHeadingElement>) {
  const cls = ["shadcn-card-title", className].filter(Boolean).join(" ");
  return (
    <h3 className={cls} {...rest}>
      {children}
    </h3>
  );
}

// CardDescription renders secondary supporting text inside a CardHeader.
export function CardDescription({ className = "", children, ...rest }: React.HTMLAttributes<HTMLParagraphElement>) {
  const cls = ["shadcn-card-desc", className].filter(Boolean).join(" ");
  return (
    <p className={cls} {...rest}>
      {children}
    </p>
  );
}

// CardContent renders the body slot of a Card.
export function CardContent({ className = "", children, ...rest }: CardProps) {
  return (
    <div className={className} {...rest}>
      {children}
    </div>
  );
}

// CardFooter groups the actions that complete the card's task.
export function CardFooter({ className = "", ...rest }: CardProps) {
  return <div className={["shadcn-card-footer", className].filter(Boolean).join(" ")} {...rest} />;
}

export interface BadgeProps extends React.HTMLAttributes<HTMLSpanElement> {
  variant?: "default" | "accent" | "success" | "warning" | "destructive" | "outline";
  children?: React.ReactNode;
}

// Badge renders a compact pill label for status, verification kind, or active policy outcomes.
export function Badge({ variant = "default", className = "", children, ...rest }: BadgeProps) {
  const variantCls = variant === "default" ? "" : "shadcn-badge-" + variant;
  const cls = ["shadcn-badge", "highbay-badge", variantCls, className].filter(Boolean).join(" ");
  return (
    <span className={cls} {...rest}>
      {children}
    </span>
  );
}

export interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: "default" | "primary" | "secondary" | "ghost" | "pill";
  children?: React.ReactNode;
}

// Button renders an accessible action button or toggle pill. Only the page's
// single primary action uses variant="primary", which also marks
// data-primary-action="true" for automated and visual verification.
export const Button = React.forwardRef<HTMLButtonElement, ButtonProps>(function Button(
  { variant = "default", className = "", type = "button", children, ...rest },
  ref
) {
  const variantCls =
    variant === "pill" ? "highbay-pill" : variant === "default" ? "highbay-btn"
      : "highbay-btn shadcn-btn-" + variant + " highbay-btn-" + variant;
  const cls = ["shadcn-btn", variantCls, className].filter(Boolean).join(" ");
  return (
    <button
      ref={ref}
      type={type}
      className={cls}
      data-primary-action={variant === "primary" ? "true" : undefined}
      {...rest}
    >
      {children}
    </button>
  );
});

// Separator places a quiet boundary between related sections.
export function Separator() {
  return <hr className="shadcn-separator" />;
}

// Label associates a field with its visible name.
export function Label({ className = "", ...rest }: React.LabelHTMLAttributes<HTMLLabelElement>) {
  return <label className={["shadcn-label", className].filter(Boolean).join(" ")} {...rest} />;
}

// Textarea keeps multiline fields on the same typography and focus system.
export function Textarea({ className = "", ...rest }: React.ComponentPropsWithRef<"textarea">) {
  return <textarea className={["shadcn-textarea", className].filter(Boolean).join(" ")} {...rest} />;
}

// Select renders a dropdown styled like the buttons beside it. The <select>
// stays native, so the browser keeps its keyboard, screen-reader, form and
// mobile-picker behaviour; the wrapper only draws the chevron. className lays
// out the wrapper; every other prop, and the ref, goes to the <select>.
export const Select = React.forwardRef<HTMLSelectElement, React.ComponentPropsWithoutRef<"select">>(function Select(
  { className = "", ...rest },
  ref
) {
  return (
    <span className={["highbay-select", className].filter(Boolean).join(" ")}>
      <select ref={ref} className="highbay-select-control" {...rest} />
    </span>
  );
});

export interface AlertProps extends React.HTMLAttributes<HTMLDivElement> {
  variant?: "default" | "warning" | "destructive";
  children?: React.ReactNode;
}

// Alert renders a callout banner for warnings, errors, or preserved drafts.
export function Alert({ variant = "default", className = "", children, ...rest }: AlertProps) {
  const variantCls =
    variant === "destructive"
      ? "shadcn-alert-destructive highbay-error"
      : variant === "warning"
      ? "shadcn-alert-warning"
      : "";
  const cls = ["shadcn-alert", variantCls, className].filter(Boolean).join(" ");
  return (
    <div className={cls} {...rest}>
      {children}
    </div>
  );
}

export interface ResponsiveTableProps extends React.TableHTMLAttributes<HTMLTableElement> {
  ariaLabel: string;
  children?: React.ReactNode;
}

// ResponsiveTable wraps a semantic HTML table in a keyboard-scrollable container-query region.
export function ResponsiveTable({ ariaLabel, children, ...rest }: ResponsiveTableProps) {
  return (
    <div className="highbay-table-wrap" role="region" aria-label={ariaLabel} tabIndex={0}>
      <table className="shadcn-table" role="table" {...rest}>
        {children}
      </table>
    </div>
  );
}
