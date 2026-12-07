// Workspace addresses identify the project, the user's requests, or one change.
// WorkspaceAddress is what an ordinary link or a history entry opens.
export type WorkspaceAddress = { kind: "project" | "needs-you" } | { kind: "change"; id: string };

// workspaceURL builds a stable address for the subject shown in the browser.
export function workspaceURL(address: WorkspaceAddress): string {
  if (address.kind === "change") return "/views?" + new URLSearchParams({ change: address.id });
  return address.kind === "needs-you" ? "/views?view=needs-you" : "/views";
}

// addressFromURL selects the bookmarked view or the project landing page.
export function addressFromURL(search: string): WorkspaceAddress {
  const query = new URLSearchParams(search);
  const change = query.get("change");
  if (change !== null && change !== "") return { kind: "change", id: change };
  return { kind: query.get("view") === "needs-you" ? "needs-you" : "project" };
}
