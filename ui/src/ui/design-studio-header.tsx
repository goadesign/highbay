// Unified non-morphing header and tab bar shared across a change's Design
// Overview, Architecture, Contracts, Goa source, Design doc, and Before-and-after views.
import React, { useEffect, useRef } from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import { WorkspaceLink } from "./workspace-bar";

export type DesignStudioTab = "overview" | "architecture" | "contracts" | "source" | "document" | "changes";

export interface DesignStudioHeaderProps {
  title: string;
  activeTab: DesignStudioTab;
  showChanges: boolean;
  overviewAddress: WorkspaceAddress;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  eyebrow?: React.ReactNode;
  titleAction?: React.ReactNode;
  actions?: React.ReactNode;
  notices?: React.ReactNode;
}

// DesignStudioHeader keeps one stable title, primary action slot, and tab bar
// across every Design view so switching tabs never morphs the page chrome.
export function DesignStudioHeader({
  title,
  activeTab,
  showChanges,
  overviewAddress,
  designAddress,
  onNavigate,
  eyebrow,
  titleAction,
  actions,
  notices,
}: DesignStudioHeaderProps) {
  const navRef = useRef<HTMLElement>(null);
  useEffect(() => {
    const nav = navRef.current;
    const active = nav?.querySelector('[aria-current="page"]');
    if (nav === null || active === undefined || active === null) return;
    // Move only the tab strip when its selected tab is outside the viewport.
    const reveal = () => {
      const bounds = nav.getBoundingClientRect();
      const tab = active.getBoundingClientRect();
      if (tab.right > bounds.right) nav.scrollLeft += tab.right - bounds.right;
      if (tab.left < bounds.left) nav.scrollLeft += tab.left - bounds.left;
    };
    reveal();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(reveal);
    observer.observe(nav);
    return () => observer.disconnect();
  }, [activeTab, showChanges]);
  const tabs: { id: DesignStudioTab; label: string; address: WorkspaceAddress }[] = [
    { id: "overview", label: "Overview", address: overviewAddress },
    { id: "architecture", label: "Architecture", address: designAddress({ kind: "architecture" }) },
    { id: "contracts", label: "Contracts", address: designAddress({ kind: "contracts" }) },
    { id: "source", label: "Goa source", address: designAddress({ kind: "source" }) },
    { id: "document", label: "Design doc", address: designAddress({ kind: "document" }) },
  ];
  if (showChanges) {
    tabs.push({ id: "changes", label: "Before and after", address: designAddress({ kind: "changes" }) });
  }

  return (
    <header className="design-studio-head">
      {eyebrow === undefined ? null : <div className="design-studio-eyebrow">{eyebrow}</div>}
      <div className="design-studio-title-row">
        <div className="design-studio-lead section-heading">
          <h1>{title}</h1>
          {titleAction}
        </div>
        {actions === undefined ? null : <div className="design-studio-actions">{actions}</div>}
      </div>
      <nav ref={navRef} className="overview-tabs" aria-label="Design studio">
        {tabs.map((tab) => (
          <WorkspaceLink
            key={tab.id}
            address={tab.address}
            onNavigate={onNavigate}
            current={tab.id === activeTab}
          >
            {tab.label}
          </WorkspaceLink>
        ))}
      </nav>
      {notices}
    </header>
  );
}
