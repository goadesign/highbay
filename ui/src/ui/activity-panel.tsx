// The workspace shell uses one fixed panel for observed work and recovery.
import React, { useEffect, useId, useLayoutEffect, useRef } from "react";
import type { ProgressStep } from "../types";
import { Icon } from "./icon";
import { motionDuration } from "./motion";
import { Button, LinkButton } from "./primitives";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;
const rowMotion = "activity-row-position";

export interface ActivityPanelAction {
  label: string;
  disabled?: boolean;
  onClick: React.MouseEventHandler<HTMLButtonElement>;
}

export interface ActivityPanelRow {
  title: string;
  updateID?: string;
  detail: string;
  count?: string;
  tone: "working" | "queued" | "you" | "stopped" | "done";
  announcement: string;
  action?: ActivityPanelAction;
}

export interface ActivityPanelRole {
  handle: string;
  updateID?: string;
  title: string;
  summary?: string;
  error?: string | null;
  steps?: readonly ProgressStep[];
  messages?: ActivityPanelAction;
  actions?: readonly (ActivityPanelAction & { id: string })[];
}

export interface ActivityPanelGroup {
  id: string;
  title?: string;
  roles: readonly ActivityPanelRole[];
}

interface ActivityPanelProps {
  row: ActivityPanelRow | undefined;
  groups: readonly ActivityPanelGroup[];
  expanded: boolean;
  focusHandle?: string | null;
  onFocusHandled?: () => void;
  onToggle: () => void;
}

// ActivityPanel keeps the same disclosure and adjacent action on desktop and
// phone. Only the expanded list moves, so opening it never reflows the stage.
export function ActivityPanel({ row, groups, expanded, focusHandle, onFocusHandled, onToggle }: ActivityPanelProps) {
  const details = useId();
  const disclosure = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const rowPositions = useRef(new Map<HTMLElement, number>());
  const shown = row !== undefined;
  useIsomorphicLayoutEffect(() => {
    const section = panel.current;
    const host = section?.parentElement;
    if (section === null || host === undefined || host === null) return;
    // Keep the viewport that opened. Later rows scroll inside it, and the
    // stylesheet still bounds the panel when the viewport or dock changes.
    const measure = () => {
      const height = section.offsetHeight;
      if (expanded && height > 0 && section.style.blockSize === "") {
        section.style.blockSize = `${height}px`;
      }
      host.style.setProperty("--workspace-activity-h", `${height}px`);
    };
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(section);
    measure();
    return () => {
      observer?.disconnect();
      section.style.removeProperty("block-size");
      host.style.removeProperty("--workspace-activity-h");
    };
  }, [shown, expanded]);
  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    const before = rowPositions.current;
    const after = new Map<HTMLElement, number>();
    rowPositions.current = after;
    if (!expanded || viewport === null || viewport.getClientRects().length === 0) return;
    const style = getComputedStyle(viewport);
    const duration = motionDuration(style, "--dur-short");
    const easing = style.getPropertyValue("--ease-standard").trim();
    for (const item of viewport.querySelectorAll<HTMLElement>("[data-activity-role]")) {
      const top = item.offsetTop;
      after.set(item, top);
      const previous = before.get(item);
      if (previous === undefined || previous === top || !(duration > 0) ||
        typeof item.getAnimations !== "function") continue;
      const running = item.getAnimations().find((animation) => animation.id === rowMotion);
      const transform = running === undefined ? "none" : getComputedStyle(item).transform;
      const offset = transform === "none" ? 0 : new DOMMatrixReadOnly(transform).m42;
      running?.cancel();
      // Keep a surviving row at its previous visual position in the first
      // frame, then move it into the space left by completed work.
      item.animate([
        { transform: `translateY(${previous - top + offset}px)` },
        { transform: "translateY(0)" },
      ], { id: rowMotion, duration, easing, fill: "backwards" });
    }
  }, [expanded, groups]);
  useEffect(() => {
    if (!expanded || !focusHandle) return;
    const frame = window.requestAnimationFrame(() => {
      const roles = panel.current?.querySelectorAll<HTMLElement>("[data-activity-role]");
      const role = Array.from(roles ?? []).find((element) => element.dataset.activityRole === focusHandle);
      const action = role?.querySelector<HTMLElement>("[data-activity-recovery]:not(:disabled)");
      (action ?? role ?? disclosure.current)?.focus();
      onFocusHandled?.();
    });
    return () => window.cancelAnimationFrame(frame);
  }, [expanded, focusHandle, onFocusHandled]);
  return (
    <>
      <span className="highbay-visually-hidden" role="status">{row?.announcement}</span>
      {row === undefined ? null : (
        <section
          className="workspace-activity-panel"
          ref={panel}
          aria-label="Team activity"
          data-expanded={expanded}
          data-tone={row.tone}
          onKeyDown={(event) => {
            if (event.key !== "Escape" || !expanded) return;
            event.preventDefault();
            event.stopPropagation();
            onToggle();
            disclosure.current?.focus();
          }}
        >
          <div className="activity-panel-header" data-activity-update={row.updateID}>
            <Button
              variant="ghost"
              ref={disclosure}
              aria-expanded={expanded}
              aria-controls={details}
              onClick={onToggle}
            >
              <span className="activity-panel-dot" aria-hidden="true" />
              <span className="activity-panel-line">
                <strong>{row.title}</strong>
                {row.detail === "" ? null : <> <span className="activity-panel-separator">·</span> {row.detail}</>}
              </span>
              {row.count === undefined ? null : <span className="activity-panel-count">{row.count}</span>}
              <Icon name="caret" />
            </Button>
            {row.action === undefined || expanded ? null : (
              <Button variant="secondary" disabled={row.action.disabled} onClick={row.action.onClick}>
                {row.action.label}
              </Button>
            )}
          </div>
          <div className="activity-panel-details" id={details} hidden={!expanded} ref={list}>
            {groups.map((group) => (
              <div className="activity-panel-group" key={group.id} data-activity-subject={group.id}>
                {group.title === undefined ? null : <h2 className="activity-panel-subject">{group.title}</h2>}
                {group.roles.map((role) => (
                  <div className="activity-panel-role" key={role.handle} data-activity-role={role.handle}
                    data-activity-update={role.updateID} tabIndex={-1}>
                    <p className="activity-panel-role-title"><strong>{role.title}</strong>
                      {role.summary === undefined ? null : <span>{role.summary}</span>}
                    </p>
                    {role.error ? <p className="workspace-error" role="alert">{role.error}</p> : null}
                    {role.steps === undefined || role.steps.length === 0 ? null : (
                      <ol className="activity-panel-checklist">
                        {role.steps.map((step, index) => (
                          <li key={index} data-state={step.status}>
                            <span className="activity-panel-step-mark" aria-hidden="true">
                              {step.status === "done" ? <Icon name="check" /> : null}
                            </span>
                            <span className="highbay-visually-hidden">
                              {step.status === "done" ? "Done. " : step.status === "in_progress" ? "In progress. " : "To do. "}
                            </span>
                            <span>{step.title}
                              {step.detail === undefined ? null : <small>{step.detail}</small>}
                            </span>
                          </li>
                        ))}
                      </ol>
                    )}
                    {role.messages === undefined ? null : (
                      <div className="activity-panel-messages">
                        <LinkButton variant="text" onClick={role.messages.onClick}>
                          {role.messages.label}
                        </LinkButton>
                      </div>
                    )}
                    {role.actions === undefined || role.actions.length === 0 ? null : (
                      <div className="activity-panel-actions">
                        {role.actions.map((action) => (
                          <Button key={action.id} variant="secondary" disabled={action.disabled} onClick={action.onClick}
                            data-activity-recovery={action.id === "recovery" ? "" : undefined}>
                            {action.label}
                          </Button>
                        ))}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            ))}
          </div>
        </section>
      )}
    </>
  );
}
