// Workspace addresses identify the project, the user's requests, or one change.
import type { ChangeRevision, VerificationCheckLocation } from "../types";

// changeRevisionKey distinguishes the exact proposal or agreement from other revisions.
export function changeRevisionKey(revision: ChangeRevision): string {
  return JSON.stringify([revision.change_id, revision.request_revision]);
}

// WalkPath names a case or alternate branch declared in an evaluated flow.
export type WalkPath = { kind: "example" | "branch"; key: string };

// WalkFlowPosition bookmarks the selected step and diagram within a flow.
export type WalkFlowPosition = {
  kind: "flow"; flowKey: string; path?: WalkPath; tick?: number; stepKey?: string; diagram?: "system" | "sequence"; focusTool?: string;
};

// WalkPosition bookmarks one flow and case, or the scope at the end of a walk.
export type WalkPosition = { kind: "scope" } | WalkFlowPosition;

// FlowActionOrigin identifies the step or unused-action list that opened a contract.
export type FlowActionOrigin =
  | { kind: "step"; flowKey: string; stepKey: string; walk?: Pick<WalkFlowPosition, "path" | "diagram"> }
  | { kind: "unused"; flowKey?: string };

// DesignPosition identifies an evaluated record within a proposal or the merged project.
export type DesignPosition =
  | { kind: "overview"; flowKey?: string; stepKey?: string; focusTool?: string }
  | { kind: "architecture"; viewKey?: string; selection?: string; flowKey?: string }
  | { kind: "contracts"; serviceKey?: string; exposure?: string; typeKey?: string; fromFlow?: FlowActionOrigin }
  | { kind: "source"; file?: string; line?: number; column?: number; declaration?: { service: string; method?: string } }
  | { kind: "document"; file?: string; section?: string; format?: "markdown"; update?: string; repositoryCommit?: string }
  | { kind: "changes" };

// AnswerReceiptAddress identifies a saved answer or the exact update that owns it.
export type AnswerReceiptAddress =
  | { kind: "recorded"; decisionKey: string }
  | { kind: "update"; updateID: string };

type ProposalAddress = { revision: string; saved?: true } & (
  { decision?: string; receipt?: AnswerReceiptAddress; walk?: never; design?: never; focus?: never } |
  { walk: WalkPosition; decision?: never; design?: never; receipt?: never; focus?: never } |
  { design: DesignPosition; decision?: never; walk?: never; receipt?: never; focus?: never } |
  { focus: "review-recovery"; saved?: never; decision?: never; receipt?: never; walk?: never; design?: never }
);

// isProposalOverview identifies the proposal itself, with no focused reply,
// Walk position, or inspection tab.
export function isProposalOverview(proposal: ProposalAddress): boolean {
  return proposal.decision === undefined && proposal.receipt === undefined &&
    proposal.walk === undefined && proposal.design === undefined;
}

// VerdictTab names the three inline sections inside Validate.
export type VerdictTab = "overview" | "try" | "evidence";

// VerificationCheckLink names one public check in the project that posted it.
// Invalid links keep their destination long enough to explain why it cannot open.
export type VerificationCheckLink =
  | { kind: "check"; project: string; location: VerificationCheckLocation }
  | { kind: "invalid" };

// VerdictAddress keeps the originating verdict fixed while switching Validate tabs or reading another run.
export interface VerdictAddress {
  kind: "verdict";
  id: string;
  runID: string;
  tab?: VerdictTab;
  evidenceRunID?: string;
  checkLink?: VerificationCheckLink;
}

// BuildAddress can focus an existing action. The Work link carries the group
// the person saw so focus can fall back to its heading if that group changes.
export type BuildAddress =
  | { kind: "build"; focus?: "service-startup" }
  | { kind: "build"; focus: "waiting-requests"; expectedGroup?: string };

// DiscoverIntent addresses one Discover preview directly from a link without
// mutating stored per-tab preferences.
export type DiscoverIntent = "import-fixes";

// WorkspaceAddress is what an ordinary link or a history entry opens. A
// project-design address without a design position is the Current design
// landing: it opens the first tab that has content rather than a named tab.
export type WorkspaceAddress =
  | { kind: "project"; discover?: DiscoverIntent }
  | { kind: "build-requests" }
  | BuildAddress
  | { kind: "project-design"; design?: DesignPosition }
  | { kind: "change"; id: string; discover: true; proposal?: never }
  | { kind: "change"; id: string; discover?: undefined; proposal?: ProposalAddress }
  | VerdictAddress;

// workspaceURL builds a stable address for the subject shown in the browser.
export function workspaceURL(address: WorkspaceAddress): string {
  if (address.kind === "verdict") {
    const query = new URLSearchParams({ change: address.id, verdict: address.runID });
    if (address.tab === "try") {
      query.set("tab", "try");
    } else if (address.tab === "evidence") {
      query.set("tab", "evidence");
      const link = address.checkLink;
      if (link?.kind === "check") {
        query.set("project", link.project);
        query.set("scenario", link.location.scenario_id);
        query.set("check", String(link.location.check_index));
      } else if (link?.kind === "invalid") {
        query.set("check", "");
      } else if (address.evidenceRunID !== undefined && address.evidenceRunID !== address.runID) {
        query.set("run", address.evidenceRunID);
      }
    }
    return "/views?" + query;
  }
  if (address.kind === "project-design") {
    const query = new URLSearchParams();
    writeDesignPosition(query, address.design);
    return "/views?" + query;
  }
  if (address.kind === "change") {
    const query = new URLSearchParams({ change: address.id });
    if (address.discover) {
      query.set("stage", "discover");
      return "/views?" + query;
    }
    if (address.proposal !== undefined) {
      query.set("revision", address.proposal.revision);
      if (address.proposal.saved) query.set("version", "saved");
      if (address.proposal.focus !== undefined) query.set("focus", address.proposal.focus);
      if (address.proposal.decision !== undefined) query.set("decision", address.proposal.decision);
      const receipt = address.proposal.receipt;
      if (receipt?.kind === "update") query.set("answer-update", receipt.updateID);
      else if (receipt !== undefined) query.set("recorded-answer", receipt.decisionKey);
      const walk = address.proposal.walk;
      if (walk?.kind === "scope") query.set("walk", "scope");
      if (walk?.kind === "flow") {
        query.set("walk", "flow");
        query.set("flow", walk.flowKey);
        if (walk.path !== undefined) query.set(walk.path.kind, walk.path.key);
        if (walk.stepKey !== undefined) query.set("step", walk.stepKey);
        else if (walk.tick !== undefined) query.set("tick", String(walk.tick));
        if (walk.diagram !== undefined) query.set("diagram", walk.diagram);
        if (walk.focusTool !== undefined) query.set("focus-tool", walk.focusTool);
      }
      if (address.proposal.design !== undefined) writeDesignPosition(query, address.proposal.design);
    }
    return "/views?" + query;
  }
  if (address.kind === "build" && address.focus !== undefined) return `/views?view=build&focus=${address.focus}`;
  if (address.kind === "project") {
    return address.discover === undefined ? "/views" : `/views?discover=${address.discover}`;
  }
  return `/views?view=${address.kind}`;
}

// addressFromURL selects the bookmarked view or the project landing page.
export function addressFromURL(search: string): WorkspaceAddress {
  const query = new URLSearchParams(search);
  const change = query.get("change");
  const runID = query.get("verdict");
  const checkLink = verificationCheckLinkFromURL(query);
  if (checkLink !== undefined) {
    return { kind: "verdict", id: change ?? "", runID: runID ?? "", tab: "evidence", checkLink };
  }
  if (change !== null && change !== "") {
    if (runID !== null && runID !== "") {
      const rawTab = query.get("tab");
      const tab: VerdictTab | undefined = rawTab === "try" ? "try" : rawTab === "evidence" ? "evidence" : undefined;
      const run = query.get("run") || undefined;
      return {
        kind: "verdict",
        id: change,
        runID,
        tab,
        evidenceRunID: tab === "evidence" && run !== undefined && run !== runID ? run : undefined,
      };
    }
    const revision = query.get("revision");
    if (revision !== null && revision !== "") {
      const saved = query.get("version") === "saved" ? true : undefined;
      const walk = walkFromURL(query);
      if (walk !== undefined) return { kind: "change", id: change, proposal: { revision, saved, walk } };
      const design = designFromURL(query, true);
      if (design !== undefined) return { kind: "change", id: change, proposal: { revision, saved, design } };
      const update = query.get("answer-update");
      const recorded = query.get("recorded-answer");
      const receipt: AnswerReceiptAddress | undefined = update
        ? { kind: "update", updateID: update }
        : recorded ? { kind: "recorded", decisionKey: recorded } : undefined;
      const decision = query.get("decision") || undefined;
      if (saved === undefined && decision === undefined && receipt === undefined && query.get("focus") === "review-recovery") {
        return { kind: "change", id: change, proposal: { revision, focus: "review-recovery" } };
      }
      return { kind: "change", id: change, proposal: {
        revision, saved, decision, receipt,
      } };
    }
    if (query.get("stage") === "discover") {
      return { kind: "change", id: change, discover: true };
    }
    return { kind: "change", id: change };
  }
  const design = designFromURL(query);
  if (design !== undefined) return { kind: "project-design", design };
  const view = query.get("view");
  if (view === "build") {
    const focus = query.get("focus");
    return focus === "service-startup" || focus === "waiting-requests" ? { kind: "build", focus } : { kind: "build" };
  }
  if (view === "current") return { kind: "project-design" };
  if (view === "build-requests") return { kind: "build-requests" };
  const discover: DiscoverIntent | undefined = query.get("discover") === "import-fixes" ? "import-fixes" : undefined;
  return discover === undefined ? { kind: "project" } : { kind: "project", discover };
}

// verificationReplyAddress opens only an exact verification link served by
// this workspace. Other message links retain their normal browser behavior.
export function verificationReplyAddress(destination: string, origin: string): VerdictAddress | undefined {
  let url: URL;
  try {
    url = new URL(destination);
  } catch {
    return undefined;
  }
  if (url.origin !== origin || url.pathname !== "/views" || url.hash !== "" ||
      url.username !== "" || url.password !== "") return undefined;
  const address = addressFromURL(url.search);
  return address.kind === "verdict" && address.checkLink?.kind === "check" ? address : undefined;
}

// verificationCheckLinkFromURL accepts only one complete check location. A
// different evidence run would make the link name two possible reports.
function verificationCheckLinkFromURL(query: URLSearchParams): VerificationCheckLink | undefined {
  if (!query.has("project") && !query.has("scenario") && !query.has("check")) return;
  const project = query.get("project");
  const scenario = query.get("scenario");
  const check = query.get("check");
  const exactFields = ["project", "change", "verdict", "tab", "scenario", "check"];
  if (!project || !scenario || !check || !query.get("change") || !query.get("verdict") ||
      query.get("tab") !== "evidence" || query.has("run") ||
      exactFields.some((key) => query.getAll(key).length !== 1) || !/^(0|[1-9][0-9]*)$/.test(check)) {
    return { kind: "invalid" };
  }
  const index = Number(check);
  if (!Number.isSafeInteger(index)) return { kind: "invalid" };
  return { kind: "check", project, location: { scenario_id: scenario, check_index: index } };
}

// writeDesignPosition encodes only the identifiers the current design view reads.
// An undefined design is the Current design landing and is written as the
// distinct view value "current", so it can never be confused with a missing
// or defaulted tab in an existing link.
function writeDesignPosition(query: URLSearchParams, design: DesignPosition | undefined) {
  if (design === undefined) {
    query.set("view", "current");
    return;
  }
  query.set("view", design.kind);
  switch (design.kind) {
    case "overview":
      if (design.flowKey !== undefined) query.set("flow", design.flowKey);
      if (design.stepKey !== undefined) query.set("step", design.stepKey);
      if (design.focusTool !== undefined) query.set("focus-tool", design.focusTool);
      break;
    case "architecture":
      if (design.viewKey !== undefined) query.set("diagram", design.viewKey);
      if (design.selection !== undefined) query.set("element", design.selection);
      if (design.flowKey !== undefined) query.set("flow", design.flowKey);
      break;
    case "contracts":
      if (design.serviceKey !== undefined) query.set("service", design.serviceKey);
      if (design.exposure !== undefined) query.set("exposure", design.exposure);
      if (design.typeKey !== undefined) query.set("type", design.typeKey);
      if (design.fromFlow !== undefined) {
        if (design.fromFlow.flowKey !== undefined) query.set("flow", design.fromFlow.flowKey);
        if (design.fromFlow.kind === "unused") {
          query.set("from-unused", "1");
        } else {
          query.set("step", design.fromFlow.stepKey);
          const walk = design.fromFlow.walk;
          if (walk !== undefined) {
            query.set("from-walk", "1");
            if (walk.path !== undefined) query.set(walk.path.kind, walk.path.key);
            if (walk.diagram !== undefined) query.set("diagram", walk.diagram);
          }
        }
      }
      break;
    case "source":
      if (design.declaration !== undefined) {
        query.set("service", design.declaration.service);
        if (design.declaration.method !== undefined) query.set("method", design.declaration.method);
      } else {
        if (design.file !== undefined) query.set("file", design.file);
        if (design.line !== undefined) query.set("line", String(design.line));
        if (design.column !== undefined) query.set("column", String(design.column));
      }
      break;
    case "document":
      if (design.file !== undefined) query.set("file", design.file);
      if (design.section !== undefined) query.set("section", design.section);
      if (design.format !== undefined) query.set("format", design.format);
      if (design.update !== undefined) query.set("update", design.update);
      if (design.repositoryCommit !== undefined) query.set("repository-document", design.repositoryCommit);
      break;
  }
}

// designFromURL reopens the same declared view or contract at its saved revision.
function designFromURL(query: URLSearchParams, savedDesign = false): DesignPosition | undefined {
  switch (query.get("view")) {
    case "overview": {
      const stepKey = query.get("step");
      const focusTool = query.get("focus-tool");
      return { kind: "overview", flowKey: query.get("flow") || undefined,
        ...(stepKey ? { stepKey } : {}), ...(focusTool ? { focusTool } : {}) };
    }
    case "architecture":
      return {
        kind: "architecture",
        viewKey: query.get("diagram") || undefined,
        selection: query.get("element") || undefined,
        flowKey: query.get("flow") || undefined,
      };
    case "contracts": {
      const flowKey = query.get("flow");
      const stepKey = query.get("step");
      let fromFlow: FlowActionOrigin | undefined;
      if (query.get("from-unused") === "1") {
        fromFlow = { kind: "unused", flowKey: flowKey || undefined };
      } else if (flowKey && stepKey) {
        const walk = query.get("from-walk") === "1"
          ? { path: walkPathFromURL(query), diagram: walkDiagramFromURL(query) } : undefined;
        fromFlow = { kind: "step", flowKey, stepKey, walk };
      }
      return { kind: "contracts", serviceKey: query.get("service") || undefined,
        exposure: query.get("exposure") || undefined, typeKey: query.get("type") || undefined,
        ...(fromFlow === undefined ? {} : { fromFlow }) };
    }
    case "source": {
      const service = query.get("service");
      if (service) return { kind: "source", declaration: { service, method: query.get("method") || undefined } };
      const coordinate = (key: string) => {
        const value = Number(query.get(key));
        return Number.isSafeInteger(value) && value > 0 ? value : undefined;
      };
      return { kind: "source", file: query.get("file") || undefined, line: coordinate("line"), column: coordinate("column") };
    }
    case "document": {
      const format = query.get("format");
      return { kind: "document", file: query.get("file") || undefined, section: query.get("section") || undefined, update: query.get("update") || undefined,
        format: format === "markdown" ? format : undefined,
        repositoryCommit: savedDesign ? query.get("repository-document") || undefined : undefined };
    }
    case "changes": return { kind: "changes" };
  }
}

// walkFromURL reads the flow, authored path, step, and chosen type of diagram.
function walkFromURL(query: URLSearchParams): WalkPosition | undefined {
  const view = query.get("walk");
  if (view === "scope") return { kind: "scope" };
  const flowKey = query.get("flow");
  if (view !== "flow" || !flowKey) return undefined;
  const path = walkPathFromURL(query);
  const rawTick = query.get("tick");
  const tick = rawTick ? Number(rawTick) : Number.NaN;
  const stepKey = query.get("step") || undefined;
  const focusTool = query.get("focus-tool");
  return {
    kind: "flow", flowKey, path, ...(stepKey === undefined ? {} : { stepKey }),
    tick: stepKey === undefined && Number.isSafeInteger(tick) && tick >= 0 ? tick : undefined,
    diagram: walkDiagramFromURL(query),
    ...(focusTool ? { focusTool } : {}),
  };
}

function walkDiagramFromURL(query: URLSearchParams): WalkFlowPosition["diagram"] {
  const diagram = query.get("diagram");
  return diagram === "sequence" || diagram === "system" ? diagram : undefined;
}

function walkPathFromURL(query: URLSearchParams): WalkPath | undefined {
  const example = query.get("example");
  const branch = query.get("branch");
  if (example) return { kind: "example", key: example };
  if (branch) return { kind: "branch", key: branch };
  return undefined;
}
