// Read the latest work an agent actually reported for its active assignment.
import { useEffect, useState } from "react";
import type { ProgressStep, TeamRoleState } from "../types";

interface RoleLiveWork {
  headline: string;
  steps: readonly ProgressStep[];
}

// useCalmNow refreshes relative timestamps every 30 seconds while active and
// visible, avoiding noisy 1-second stopwatch ticking in active stage chrome.
export function useCalmNow(active: boolean): number {
  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    if (!active || typeof window === "undefined") return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => {
      if (typeof document === "undefined" || !document.hidden) setNowMs(Date.now());
    }, 30_000);
    return () => window.clearInterval(timer);
  }, [active]);
  return nowMs;
}

// resolveRoleLiveWork selects the last reported checklist or one current
// source of activity. A reported checklist stays visible across turn pauses
// (waiting) and human-input pauses (needs_you) without pulsing.
export function resolveRoleLiveWork(role: TeamRoleState): RoleLiveWork | undefined {
  if (role.state === "starting") {
    return {
      headline: role.activity?.trim() || "Starting…",
      steps: [],
    };
  }
  const working = role.state === "working";
  const betweenSteps = role.state === "waiting" || role.state === "needs_you";
  if (!working && (!betweenSteps || role.progress === undefined)) return undefined;
  if (role.progress !== undefined) {
    return {
      headline: role.progress.headline,
      steps: role.progress.steps ?? [],
    };
  }
  const headline = role.observed_activity?.trim() || role.activity?.trim();
  return headline ? { headline, steps: [] } : undefined;
}
