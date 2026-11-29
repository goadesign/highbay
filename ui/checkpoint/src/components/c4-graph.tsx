// c4-graph.tsx renders the deterministic 3-column C4 architecture topology SVG
// inside Highbay Studio's Change Workspace ("How it will be built").

import React from "react";
import {
  C4ContainerItem,
  C4EdgeItem,
} from "../types";

const KIND_TITLES: Readonly<Record<C4ContainerItem["kind"], string>> = {
  person: "Person",
  service: "Service",
  agent: "AI agent",
  toolset: "Toolset",
  system: "External system",
  container: "Service",
  component: "Component",
};

function describeContainerSubtitle(c: C4ContainerItem): string {
  const kindLabel = KIND_TITLES[c.kind];
  const desc = c.description.replace(/\s+/g, " ").trim();
  if (desc === "" || desc.toLowerCase() === c.name.trim().toLowerCase()) {
    return kindLabel;
  }
  const maxDesc = 24;
  const shortDesc = desc.length <= maxDesc ? desc : desc.slice(0, maxDesc - 1).trimEnd() + "…";
  return kindLabel + " · " + shortDesc;
}

function columnForKind(kind: string): number {
  if (kind === "person") {
    return 0;
  }
  if (kind === "service" || kind === "agent" || kind === "component") {
    return 1;
  }
  return 2;
}

interface NodePosition {
  id: string;
  name: string;
  kind: string;
  col: number;
  row: number;
  x: number;
  y: number;
}

// C4GraphSVG renders the 3-column deterministic SVG architecture topology with
// Bezier intra-column arcs and cubic self-loops.
export function C4GraphSVG({
  containers,
  edges,
  onSelectContainer,
}: {
  containers: C4ContainerItem[];
  edges: C4EdgeItem[];
  onSelectContainer?: (containerId: string, containerName: string) => void;
}) {
  const colRows = [0, 0, 0];
  const colX = [20, 290, 560];
  const boxW = 210;
  const boxH = 54;
  const rowStep = 76;
  const posById = new Map<string, NodePosition>();

  containers.forEach((c) => {
    const col = columnForKind(c.kind);
    const row = colRows[col]++;
    posById.set(c.id, {
      id: c.id,
      name: c.name,
      kind: c.kind,
      col,
      row,
      x: colX[col],
      y: 24 + row * rowStep,
    });
  });

  const maxRows = Math.max(1, colRows[0], colRows[1], colRows[2]);
  const svgWidth = 840;
  const svgHeight = Math.max(140, maxRows * rowStep + 36);
  const pairCounts = new Map<string, number>();

  return (
    <div
      className="highbay-graph-wrap"
      role="region"
      aria-label="Service diagram"
      tabIndex={0}
    >
      <svg
        id="highbay-c4-svg"
        role={onSelectContainer !== undefined ? "group" : "img"}
        aria-label={
          "Service diagram (" +
          containers.length +
          " components, " +
          edges.length +
          " connections)"
        }
        viewBox={"0 0 " + svgWidth + " " + svgHeight}
        width={String(svgWidth)}
        height={String(svgHeight)}
      >
        <defs>
          <marker
            id="highbay-arrow"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 0 L 10 5 L 0 10 z" fill="currentColor" />
          </marker>
        </defs>
        {edges.map((e, idx) => {
          const src = posById.get(e.from_id);
          const dst = posById.get(e.to_id);
          if (!src || !dst) {
            return null;
          }
          const pairKey =
            e.from_id < e.to_id ? e.from_id + "::" + e.to_id : e.to_id + "::" + e.from_id;
          const seen = pairCounts.get(pairKey) || 0;
          pairCounts.set(pairKey, seen + 1);
          const curveOffset = (seen % 2 === 0 ? 1 : -1) * (12 + seen * 10);

          let pathD = "";
          let labelX = 0;
          let labelY = 0;
          if (e.from_id === e.to_id) {
            const sx = src.x + boxW;
            const sy = src.y + boxH / 2;
            pathD =
              "M " +
              sx +
              " " +
              (sy - 10) +
              " C " +
              (sx + 44) +
              " " +
              (sy - 32) +
              ", " +
              (sx + 44) +
              " " +
              (sy + 32) +
              ", " +
              sx +
              " " +
              (sy + 10);
            labelX = sx + 24;
            labelY = sy;
          } else if (src.col === dst.col) {
            const ix1 = src.x + boxW;
            const iy1 = src.y + boxH / 2;
            const ix2 = dst.x + boxW;
            const iy2 = dst.y + boxH / 2;
            const intraArc = 26 + seen * 18;
            const imx = ix1 + intraArc;
            const imy = (iy1 + iy2) / 2;
            pathD = "M " + ix1 + " " + iy1 + " Q " + imx + " " + imy + " " + ix2 + " " + iy2;
            labelX = imx + 4;
            labelY = imy + (seen % 2 === 0 ? -4 : 10);
          } else {
            const x1 = src.x <= dst.x ? src.x + boxW : src.x;
            const y1 = src.y + boxH / 2;
            const x2 = src.x <= dst.x ? dst.x : dst.x + boxW;
            const y2 = dst.y + boxH / 2;
            const mx = (x1 + x2) / 2;
            const my = (y1 + y2) / 2 + curveOffset;
            pathD = "M " + x1 + " " + y1 + " Q " + mx + " " + my + " " + x2 + " " + y2;
            labelX = mx;
            labelY = my - 4;
          }

          return (
            <g
              key={String(idx)}
              className="highbay-svg-edge"
              data-from-id={e.from_id}
              data-to-id={e.to_id}
              data-edge-index={String(idx)}
            >
              <path
                d={pathD}
                fill="none"
                stroke="currentColor"
                strokeWidth="1.5"
                markerEnd="url(#highbay-arrow)"
              />
              <text
                x={String(Math.round(labelX))}
                y={String(Math.round(labelY))}
                fill="currentColor"
                textAnchor="middle"
                fontSize="11"
              >
                {e.protocol}
              </text>
            </g>
          );
        })}
        {containers.map((c) => {
          const pos = posById.get(c.id);
          if (!pos) {
            return null;
          }
          return (
            <g
              key={c.id}
              id={"highbay-c4-node-" + c.id}
              className="highbay-svg-node"
              data-container-id={c.id}
              data-container-kind={c.kind}
              data-interactive={onSelectContainer !== undefined ? "true" : undefined}
              role={onSelectContainer !== undefined ? "button" : undefined}
              tabIndex={onSelectContainer !== undefined ? 0 : undefined}
              aria-label={
                onSelectContainer !== undefined
                  ? "Ask Architect about " + c.name
                  : undefined
              }
              transform={"translate(" + pos.x + "," + pos.y + ")"}
              onClick={
                onSelectContainer !== undefined ? () => onSelectContainer(c.id, c.name) : undefined
              }
              onKeyDown={
                onSelectContainer !== undefined
                  ? (event) => {
                      if (event.key === "Enter" || event.key === " ") {
                        event.preventDefault();
                        onSelectContainer(c.id, c.name);
                      }
                    }
                  : undefined
              }
            >
              <title>
                {onSelectContainer !== undefined
                  ? c.name + " — click to ask Architect"
                  : c.name}
              </title>
              <rect
                width={String(boxW)}
                height={String(boxH)}
                rx="6"
                ry="6"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.5"
              />
              <text x="10" y="21" fill="currentColor" fontSize="12" fontWeight="600">
                {c.name}
              </text>
              <text x="10" y="40" fill="currentColor" fontSize="11">
                {describeContainerSubtitle(c)}
              </text>
            </g>
          );
        })}
      </svg>
    </div>
  );
}
