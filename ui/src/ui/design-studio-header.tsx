// Unified non-morphing header and tab bar shared across a change's Design
// Overview, Architecture, Contracts, Goa source, Design doc, and Before-and-after views.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import { WorkspaceLink } from "./workspace-bar";

export type DesignStudioTab = "overview" | "architecture" | "contracts" | "source" | "document" | "changes";

export interface DesignStudioHeaderProps {
  title: string;
  // proposalArrival identifies the exact proposal that the reader explicitly opened.
  proposalArrival?: string;
  activeTab: DesignStudioTab;
  // activeTabRef lets a reader that follows a tab switch return to the new tab.
  activeTabRef?: React.Ref<HTMLAnchorElement>;
  showChanges: boolean;
  overviewAddress: WorkspaceAddress;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  eyebrow?: React.ReactNode;
  actions?: React.ReactNode;
  notices?: React.ReactNode;
}

// DesignStudioHeader keeps one stable title, primary action slot, and tab bar
// across every Design view so switching tabs never morphs the page chrome.
export function DesignStudioHeader({
  title,
  proposalArrival,
  activeTab,
  activeTabRef,
  showChanges,
  overviewAddress,
  designAddress,
  onNavigate,
  eyebrow,
  actions,
  notices,
}: DesignStudioHeaderProps) {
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
          <h1 tabIndex={proposalArrival === undefined ? undefined : -1} data-proposal-arrival={proposalArrival}>{title}</h1>
        </div>
        {actions === undefined ? null : <div className="design-studio-actions">{actions}</div>}
      </div>
      <nav className="overview-tabs" aria-label="Design studio">
        {tabs.map((tab) => (
          <WorkspaceLink
            key={tab.id}
            ref={tab.id === activeTab ? activeTabRef : undefined}
            address={tab.address}
            onNavigate={onNavigate}
            current={tab.id === activeTab}
            proposalLink={proposalArrival !== undefined}
          >
            {tab.label}
          </WorkspaceLink>
        ))}
      </nav>
      {notices}
    </header>
  );
}
