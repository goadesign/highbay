// DesignCheckLocation shows where a design check found its problem. When the
// design in view holds the document, the file name opens it at the section
// around the line; otherwise the location stays plain text, so no link points
// at a file this design cannot show.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { StudioSnapshot } from "../types";
import { sectionAtLine } from "./document-sections";
import { WorkspaceLink } from "./workspace-bar";

export interface DesignCheckLocationProps {
  file: string;
  line?: number;
  snapshot: StudioSnapshot;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}

export function DesignCheckLocation({ file, line, snapshot, address, onNavigate }: DesignCheckLocationProps) {
  const markdown = snapshot.design_docs.markdown_files[file];
  const lineText = line === undefined ? "" : `, line ${line}`;
  if (markdown === undefined) return <>{` (${file}${lineText})`}</>;
  const section = line === undefined ? undefined : sectionAtLine(markdown, line);
  return (
    <>
      {" ("}
      <WorkspaceLink address={address({ kind: "document", file, section })} onNavigate={onNavigate}>{file}</WorkspaceLink>
      {`${lineText})`}
    </>
  );
}
