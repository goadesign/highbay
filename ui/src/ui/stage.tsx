// Shared page stage frames keep solo forms, lead-and-rail decisions, wide
// design overviews, and split rehearsals on one centralized layout system.
import React, { createContext, useContext } from "react";

const StageBannerContext = createContext<React.ReactNode>(null);

// StageBannerProvider renders a stage-aligned top banner (such as an unanswered
// @You callout) inside whichever WorkspaceStage <main> is active so it aligns
// flush with the stage frame and scrolls naturally when the dock is open.
export const StageBannerProvider = StageBannerContext.Provider;

export type StageLayout = "solo" | "split" | "overview" | "wide" | "project" | "recovery" | "inspect" | "walk";

interface WorkspaceStageProps {
  layout?: StageLayout;
  view?: string;
  section?: string;
  question?: boolean;
  readyWalk?: boolean;
  children: React.ReactNode;
}

// WorkspaceStage is the single <main> frame owner across all workspace views.
export function WorkspaceStage({
  layout = "solo", view, section, question, readyWalk, children,
}: WorkspaceStageProps) {
  const banner = useContext(StageBannerContext);
  if (layout === "walk") {
    return (
      <main className="walk-page" data-layout={layout} data-view={view} data-section={section}>
        {banner}
        {children}
      </main>
    );
  }
  if (layout === "inspect") {
    return (
      <main className="inspect-page" data-layout={layout} data-view={view} data-section={section}>
        {banner}
        {children}
      </main>
    );
  }
  return (
    <main className="workspace-main" data-layout={layout} data-view={view}
      data-section={section} data-question={question || undefined} data-ready-walk={readyWalk}>
      {banner}
      {children}
    </main>
  );
}

// StageLead holds the primary task column (heading, active card or progress, and primary action).
export function StageLead({ label, children }: { label?: string; children: React.ReactNode }) {
  return (
    <section className="stage-lead" aria-label={label}>
      {children}
    </section>
  );
}

// StageRail holds supporting context beside StageLead (submitted brief, flow context, or agreed scope).
export function StageRail({ title, label, children }: { title?: string; label?: string; children: React.ReactNode }) {
  return (
    <aside className="stage-rail" aria-label={label ?? title}>
      {title === undefined ? null : <h2 className="stage-eyebrow">{title}</h2>}
      {children}
    </aside>
  );
}
