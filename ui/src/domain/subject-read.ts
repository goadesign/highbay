// The workspace reads briefs, Change Cards, and designs. These helpers keep
// the original error and choose recovery using the read result and the
// running page's build.
import type { ChangeRevision, UnreadableWorkspaceChange } from "../types";
import type { Failure } from "../transport";
import { unreadableStateHeading } from "./unreadable-state";

// SubjectReadFailure says, from the read's typed outcome, which subject errors
// are not refusals written for the person. unreadable: state is the saved
// request or build history Highbay cannot read and the step that helps, which
// replace the read's other actions. fault: the error is the server's own output
// for an unexpected failure; basedOn is what the failed design builds on when
// the Change Card records the requested revision. invalid_design_response
// means a successful design reply failed the browser's result contract.
export type SubjectReadFailure =
  | { kind: "unreadable"; state: UnreadableWorkspaceChange }
  | { kind: "fault"; basedOn?: readonly ChangeRevision[] }
  | { kind: "invalid_design_response" };

// SubjectReadError is a failed subject read as the views receive it: message
// is the read's own words, and failure, when present, says why they are not a
// refusal written for the person.
export interface SubjectReadError {
  message: string;
  failure?: SubjectReadFailure;
}

// designReadFailure keeps the reply's own error and records a successful HTTP
// response that the browser could not read as a Studio snapshot.
export function designReadFailure(result: Failure): SubjectReadError {
  const invalid = result.kind === "server" && result.status >= 200 && result.status < 300;
  return invalid ? { message: result.message, failure: { kind: "invalid_design_response" } } : { message: result.message };
}

// unreadableSubject is the error of a request that saved state Highbay could
// not read keeps closed: the request itself, or the project's build history.
export function unreadableSubject(state: UnreadableWorkspaceChange): SubjectReadError {
  return { message: `${unreadableStateHeading(state)}.`, failure: { kind: "unreadable", state } };
}

// designReloadNotice explains an unreadable snapshot when the session already
// knows that the page is from another Highbay build. Keep the original error
// available for Technical details and use the existing Reload action.
export function designReloadNotice(
  error: SubjectReadError | null | undefined,
  buildChanged: boolean,
): { message: string; details: string } | undefined {
  if (!buildChanged || error?.failure?.kind !== "invalid_design_response") return undefined;
  return {
    message: "This page could not read the design from the running Highbay version.",
    details: error.message,
  };
}

// unreadDesignRequest is what Ask the Architect drafts after a design could not
// be read. It never repeats the server's words.
export const unreadDesignRequest = "Highbay couldn’t read the design for this request. Can you check it?";

// SubjectReadNotice is what a view shows for a failed subject read: message is
// written for the person, and details is the server's own output for a fault,
// shown only when the person opens Technical details.
export interface SubjectReadNotice {
  message: string;
  details?: string;
}

// subjectReadNotice returns the words for a failed subject read. A refusal the
// service named and an unreadable request already speak to the person; a
// fault gets fixed words and keeps its output as details.
export function subjectReadNotice(error: SubjectReadError): SubjectReadNotice {
  return error.failure?.kind === "fault"
    ? { message: "Highbay couldn’t read the latest version of this design.", details: error.message }
    : { message: error.message };
}
