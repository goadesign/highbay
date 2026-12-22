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
export function subjectReadNotice(error: string, failure: SubjectReadFailure | undefined): SubjectReadNotice {
  return failure?.kind === "fault"
    ? { message: "Highbay couldn’t read the latest version of this design.", details: error }
    : { message: error };
}
