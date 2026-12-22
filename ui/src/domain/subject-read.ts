// A subject read is the workspace's read of the selected change: its brief,
// Change Card and design. When it fails, every view that shows the failure
// takes its words from subjectReadNotice, so a server fault reads the same
// everywhere and its raw output stays behind Technical details.
import type { ChangeRevision } from "../types";

// SubjectReadFailure says, from the read's typed outcome, which subject errors
// are not refusals written for the person. unreadable: the error names the
// saved request Highbay cannot read. fault: the error is the server's own output
// for an unexpected failure; basedOn is what the failed design builds on when
// the Change Card records the requested revision.
export type SubjectReadFailure =
  | { kind: "unreadable" }
  | { kind: "fault"; basedOn?: readonly ChangeRevision[] };

// SubjectReadError is a failed subject read as the views receive it: message
// is the read's own words, and failure, when present, says why they are not a
// refusal written for the person.
export interface SubjectReadError {
  message: string;
  failure?: SubjectReadFailure;
}

// SubjectReadNotice is what a view shows for a failed subject read: message is
// written for the person, details is the server's own output for a fault,
// shown only when the person opens Technical details, and architectRequest is
// what Ask the Architect drafts, which never repeats the server's words.
export interface SubjectReadNotice {
  message: string;
  details?: string;
  architectRequest: string;
}

// subjectReadNotice returns the words for a failed subject read. A refusal the
// service named and an unreadable request already speak to the person; a
// fault gets fixed words and keeps its output as details.
export function subjectReadNotice(error: SubjectReadError): SubjectReadNotice {
  const architectRequest = error.failure?.kind === "unreadable"
    ? "Highbay couldn’t read this saved request. Can you check it?"
    : "Highbay couldn’t read the design for this request. Can you check it?";
  return error.failure?.kind === "fault"
    ? { message: "Highbay couldn’t read the latest version of this design.", details: error.message, architectRequest }
    : { message: error.message, architectRequest };
}
