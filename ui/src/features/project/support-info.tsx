// Support info presents the observed project state and recent operations.
import React, { useState } from "react";
import { describeRoleChip, serverRoleAttentionByHandle, type ChangeTitle } from "../../domain/roles";
import type { BrowserSession, TraceSpan, WorkspaceOverview } from "../../types";
import { Button, ModalDialog, type ActionAvailability } from "../../ui";

/** SupportInfo copies the same named facts and operations shown in its report. */
export function SupportInfo({ open, session, workspace, changes, buildStatus, traces, refreshing, refreshed, error, availability, onClose, onRefresh }: {
  open: boolean;
  session: BrowserSession;
  workspace: WorkspaceOverview;
  changes: readonly ChangeTitle[];
  buildStatus?: string;
  traces: TraceSpan[];
  refreshing: boolean;
  refreshed: boolean;
  error: string | null;
  availability: ActionAvailability;
  onClose: () => void;
  onRefresh: () => void;
}) {
  const [copyResult, setCopyResult] = useState<string>();
  const included = workspace.open_build?.target_progress?.target.agreements ?? [];
  const waiting = new Set([...workspace.waiting_agreements, ...workspace.preparing_agreements].map((item) => item.change_id));
  const active = new Set([...workspace.designing.map((item) => item.change_id), ...included.map((item) => item.change_id), ...waiting]);
  const bands = [
    included.length > 0 ? `${included.length} in build` : "",
    workspace.designing.length > 0 ? `${workspace.designing.length} designing` : "",
    waiting.size > 0 ? `${waiting.size} waiting` : "",
  ].filter(Boolean);
  const roleAttention = serverRoleAttentionByHandle(workspace.waiting);
  const facts = [
    ["Project", session.project_name],
    ["Highbay version", session.version],
    ["Target branch", workspace.target_branch],
    ["Requests", active.size === 0 ? undefined : `${active.size} active · ${bands.join(", ")}`],
    ["Active build", buildStatus],
    ["Roles", workspace.team.roles.map((role) => {
      const { title, statusLabel } = describeRoleChip(role, role.role, changes, roleAttention);
      return (role.service_key === undefined ? title : `${title} · ${role.service_key}`) + ": " + statusLabel;
    }).join(" · ")],
  ].filter((fact): fact is [string, string] => fact[1] !== undefined && fact[1] !== "");
  const operations = traces.map((span) => ({
    key: span.span_id,
    title: span.name,
    details: (span.status === "ok" ? "Complete" : span.status === "error" ? "Failed" : "Recorded") + ` · ${span.duration_ms} ms`,
    summary: span.summary,
  }));

  async function copy() {
    const report = facts.map(([label, value]) => label + ": " + value);
    if (operations.length > 0) {
      report.push("", "Recent operations", ...operations.map(({ title, details, summary }) =>
        [title, details, summary].filter(Boolean).join(" · ")));
    }
    try {
      await navigator.clipboard.writeText(report.join("\n"));
      setCopyResult("Support info copied.");
    } catch {
      setCopyResult("Clipboard unavailable. Select and copy the support info below.");
    }
  }

  return <ModalDialog id="workspace-support" variant="sheet" open={open} title="Support info" availability={availability} onClose={() => {
    setCopyResult(undefined);
    onClose();
  }}>
    <div className="workspace-actions">
      <Button variant="secondary" onClick={() => void copy()}>Copy support info</Button>
      <Button variant="ghost" availability={availability} busy={refreshing} busyLabel="Refreshing…"
        onClick={() => { setCopyResult(undefined); onRefresh(); }}>
        Refresh operations
      </Button>
    </div>
    {copyResult === undefined ? null : <p role="status">{copyResult}</p>}
    <dl className="support-facts" aria-label="Project status">
      {facts.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}
    </dl>
    {operations.length === 0 ? null : <section aria-label="Recent operations">
      <h3>Recent operations</h3>
      <ul className="support-operations">{operations.map(({ key, title, details, summary }) => (
        <li key={key}>
          <strong>{title}</strong>
          <span>{details}</span>
          {summary === "" ? null : <small>{summary}</small>}
        </li>
      ))}</ul>
    </section>}
    {error === null ? null : <p role="alert">{error}</p>}
    {!refreshed ? null : <p role="status">Operations refreshed.</p>}
  </ModalDialog>;
}
