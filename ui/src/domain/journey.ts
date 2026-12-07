// Workspace addresses identify the project, the user's requests, or one change.
// WorkspaceAddress is what an ordinary link or a history entry opens.
export type WorkspaceAddress =
  | { kind: "project" | "needs-you" }
  | { kind: "change"; id: string; proposal?: { revision: string; decision?: string } }
  | { kind: "verdict"; id: string; runID: string };

// workspaceURL builds a stable address for the subject shown in the browser.
export function workspaceURL(address: WorkspaceAddress): string {
  if (address.kind === "verdict") {
    return "/views?" + new URLSearchParams({ change: address.id, verdict: address.runID });
  }
  if (address.kind === "change") {
    const query = new URLSearchParams({ change: address.id });
    if (address.proposal !== undefined) {
      query.set("revision", address.proposal.revision);
      if (address.proposal.decision !== undefined) query.set("decision", address.proposal.decision);
    }
    return "/views?" + query;
  }
  return address.kind === "needs-you" ? "/views?view=needs-you" : "/views";
}

// addressFromURL selects the bookmarked view or the project landing page.
export function addressFromURL(search: string): WorkspaceAddress {
  const query = new URLSearchParams(search);
  const change = query.get("change");
  if (change !== null && change !== "") {
    const runID = query.get("verdict");
    if (runID !== null && runID !== "") return { kind: "verdict", id: change, runID };
    const revision = query.get("revision");
    if (revision !== null && revision !== "") {
      return { kind: "change", id: change, proposal: { revision, decision: query.get("decision") || undefined } };
    }
    return { kind: "change", id: change };
  }
  return { kind: query.get("view") === "needs-you" ? "needs-you" : "project" };
}
