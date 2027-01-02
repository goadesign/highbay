// Saved state Highbay could not read: a request, or the project's build
// history. The server decides which step helps (recovery). The request's own
// page, the project list and Needs you name the state and that step alike.
import type { UnreadableWorkspaceChange } from "../types";

// UnreadableRequestPage is an unreadable request the person can open by its title.
export type UnreadableRequestPage = UnreadableWorkspaceChange & { change_id: string; summary: string };

// hasOwnPage reports whether a list can link to the state by its title. The
// build history belongs to no request, and a request whose text is lost has
// no title, so the project list shows their whole notice instead.
export function hasOwnPage(state: UnreadableWorkspaceChange): state is UnreadableRequestPage {
  return state.change_id !== undefined && state.summary !== undefined;
}

// unreadableStateHeading names the state and whether it is damaged or only
// could not be opened this time.
export function unreadableStateHeading(state: UnreadableWorkspaceChange): string {
  if (state.recovery === "new_request") return "Highbay can’t read one of your requests";
  const subject = state.subject === "build_history" ? "this project’s build history"
    : state.summary === undefined ? "a saved request" : `“${state.summary}”`;
  return state.recovery === "retry" ? `Highbay couldn’t open ${subject}` : `Highbay can’t read ${subject}`;
}

// unreadableRowState is a request row's short state in the project list.
export const unreadableRowState: Record<UnreadableWorkspaceChange["recovery"], string> = {
  reset_project: "Can’t be read · Reset needed",
  retry: "Couldn’t open file",
  new_request: "Can’t be read",
};

// unreadableSummary is the one sentence Needs you shows above the list.
export function unreadableSummary(states: readonly UnreadableWorkspaceChange[]): string {
  const histories = states.filter((state) => state.subject === "build_history");
  if (histories.length === 0) {
    return states.length === 1 ? "Could not read one request." : `Could not read ${states.length} requests.`;
  }
  return histories.length === states.length
    ? `${unreadableStateHeading(histories[0])}.` : "Highbay couldn’t read some saved project data.";
}
