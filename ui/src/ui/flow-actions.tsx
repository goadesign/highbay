// Show the actions at a step without adding visual weight to ordinary steps.
import React, { useEffect, useId, useRef, useState } from "react";
import { flowActionKey, flowStepActions } from "../domain/flow-actions";
import type { DesignPosition, WalkFlowPosition, WorkspaceAddress } from "../domain/journey";
import type { StudioFlow, StudioFlowStep, StudioSnapshot } from "../types";
import { restoreDocumentReadingPlace, returningFlowLink } from "./document-reading-place";
import { Icon } from "./icon";
import { Badge, LinkButton } from "./primitives";
import { WorkspaceLink } from "./workspace-bar";

// FlowActions is shared by Flows and Walk so the action and its accompanying
// work destination read the same way in both places.
export function FlowActions({ snapshot, flow, step, address, onNavigate, walk, focusedTool }: {
  snapshot: StudioSnapshot;
  flow: StudioFlow;
  step: StudioFlowStep;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  walk?: WalkFlowPosition;
  focusedTool?: string;
}) {
  const actions = flowStepActions(snapshot, flow, step);
  const diagnostics = snapshot.diagnostics.filter((item) => item.flow_key === flow.key && item.step_key === step.key);
  const noted = actions.filter((action) => action.work !== undefined);
  const quiet = actions.filter((action) => action.work === undefined);
  const ordered = [...noted, ...quiet];
  const readingKey = JSON.stringify([flow.key, step.key]);
  const [expanded, setExpanded] = useState(() => returningFlowLink(readingKey));
  const showAll = expanded || focusedTool !== undefined;
  const limit = Math.max(2, noted.length);
  const visible = showAll ? ordered : ordered.slice(0, limit);
  const hidden = ordered.length - limit;
  const region = useRef<HTMLDivElement>(null);
  const focus = useRef<HTMLAnchorElement>(null);
  const listID = useId();
  useEffect(() => {
    if (restoreDocumentReadingPlace(region.current)) return;
    if (focus.current !== null) {
      focus.current.focus({ preventScroll: true });
      focus.current.scrollIntoView?.({ block: "nearest" });
    }
  }, [focusedTool]);
  const approval = step.requires_confirmation && actions.length === 1 && actions[0].declaresConfirmation;
  const unnamed = walk !== undefined && step.by_agent !== undefined && step.uses_tools.length === 0;
  const label = approval ? "Before running:" : actions.length > 2 ? `Runs ${actions.length} actions:` : "Runs:";
  return <>
    {actions.length === 0 ? (unnamed ? <span className="flow-action-work">No action named for this step.</span> : null) : (
      <div ref={region} data-flow-reading={readingKey} className="flow-actions" data-stacked={noted.length > 0 || undefined}>
        {approval ? <Badge variant="warning">Asks a person first</Badge> : null}
        <div className="flow-action-list" id={listID}>
          {noted.length === 0 ? <span className="flow-action-label">{label}</span> : null}
          {visible.map((action, index) => (
            <span className="flow-action" key={flowActionKey(action.serviceKey, action.key)}>
              {noted.length > 0 && index === 0 ? <span className="flow-action-label">{label} </span> : null}
              <WorkspaceLink
                ref={flowActionKey(action.serviceKey, action.key) === focusedTool ? focus : undefined}
                variant="accent"
                flowLink
                address={address({ kind: "contracts", serviceKey: action.serviceKey, exposure: action.key,
                  fromFlow: { kind: "step", flowKey: flow.key, stepKey: step.key,
                    walk: walk === undefined ? undefined : { path: walk.path, diagram: walk.diagram } } })}
                onNavigate={onNavigate}>
                {action.name}
              </WorkspaceLink>
              {noted.length === 0 && index + 1 < visible.length ? "," : null}
              {action.work === undefined ? null : <span className="flow-action-work">{action.work}</span>}
            </span>
          ))}
          {hidden <= 0 || focusedTool !== undefined ? null : (
            <LinkButton variant="text" aria-controls={listID} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
              {expanded ? "Show fewer" : `+${hidden} more`}<Icon name={expanded ? "caret" : "chevron"} />
            </LinkButton>
          )}
        </div>
      </div>
    )}
    {diagnostics.map((item) => <span key={item.message} className="flow-action-work flow-action-diagnostic">{item.message}</span>)}
  </>;
}
