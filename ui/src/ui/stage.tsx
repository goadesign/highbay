// Shared page stage frames keep solo forms, lead-and-rail decisions, wide
// design overviews, and split rehearsals on one centralized layout system.
import React, { createContext, useContext, useEffect, useLayoutEffect, useRef, useState } from "react";

const NARROW_VIEWPORT_QUERY = "(max-width: 900px)";

// isNarrowViewport checks whether the browser currently matches the workspace's
// single-column mobile breakpoint (max-width: 900px).
export function isNarrowViewport(): boolean {
  return typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia(NARROW_VIEWPORT_QUERY).matches
    : false;
}

// useNarrowViewport reports whether the browser matches the workspace's
// single-column mobile breakpoint (max-width: 900px), updating on resize.
export function useNarrowViewport(): boolean {
  const [narrow, setNarrow] = useState(isNarrowViewport);
  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const mq = window.matchMedia(NARROW_VIEWPORT_QUERY);
    const update = () => setNarrow(mq.matches);
    update();
    mq.addEventListener("change", update);
    return () => mq.removeEventListener("change", update);
  }, []);
  return narrow;
}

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
  motionKey?: string;
  question?: boolean;
  readyWalk?: boolean;
  children: React.ReactNode;
}

// WorkspaceStage is the single <main> frame owner across all workspace views.
export function WorkspaceStage({
  layout = "solo", view, section, motionKey, question, readyWalk, children,
}: WorkspaceStageProps) {
  const banner = useContext(StageBannerContext);
  const frame = useRef<HTMLElement>(null);
  const previousMotionKey = useRef(motionKey);
  useLayoutEffect(() => {
    const previous = previousMotionKey.current;
    previousMotionKey.current = motionKey;
    const element = frame.current;
    if (motionKey === undefined || motionKey === previous || typeof element?.animate !== "function") return;
    const styles = getComputedStyle(element);
    const duration = Number.parseFloat(styles.getPropertyValue("--dur-short"));
    if (!(duration > 0)) return;
    const motion = element.animate([{ opacity: 0.88 }, { opacity: 1 }], {
      duration,
      easing: styles.getPropertyValue("--ease-standard").trim(),
    });
    return () => motion.cancel();
  }, [motionKey]);

  if (layout === "walk") {
    return (
      <main ref={frame} className="walk-page" data-layout={layout} data-view={view} data-section={section}>
        {banner}
        {children}
      </main>
    );
  }
  if (layout === "inspect") {
    return (
      <main ref={frame} className="inspect-page" data-layout={layout} data-view={view} data-section={section}>
        {banner}
        {children}
      </main>
    );
  }
  return (
    <main ref={frame} className="workspace-main" data-layout={layout} data-view={view}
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
