// FileVersion and FileComparison render one version of a file and one
// comparison of two versions the same way in every owner file reader, such as
// a Builder's working files and the changes Validate will merge.
import React from "react";
import type { FilePatch, FileText } from "../types";
import { patchLines } from "./patch-lines";
import { SourceCode } from "./source-code";

// fileTextOmission explains why a version or comparison shows no text.
const fileTextOmission: Record<Extract<FileText["content"], { type: "omitted" }>["value"], string> = {
  non_regular: "Highbay can show text from regular files only.",
  non_text: "This change has no text that Highbay can show here.",
  too_large: "This file is too large to show here.",
};

// FileVersion shows exact text with its final newline, distinguishes an empty
// file from a missing one, or says why no text is shown. absent names what a
// missing file means for this version.
export function FileVersion({ name, version, absent }: { name: string; version: FileText; absent: string }) {
  switch (version.content.type) {
    case "text": {
      const text = version.content.value;
      if (text === "") return <p>This file is empty.</p>;
      const finalNewline = text.endsWith("\n");
      const lines = text.split("\n");
      if (finalNewline) lines.pop();
      return (
        <SourceCode label={name} lines={lines.map((line, index) => ({ text: line, number: index + 1 }))}
          finalNewline={finalNewline} />
      );
    }
    case "absent":
      return <p>{absent}</p>;
    case "omitted":
      return <p>{fileTextOmission[version.content.value]}</p>;
  }
}

// FileComparison shows a labelled comparison with changes to display, and
// nothing when its two versions are the same. Set hideHeading when the caller
// already shows the active file and comparison label above the patch.
export function FileComparison({ label, patch, hideHeading = false }: {
  label: string;
  patch: FilePatch;
  hideHeading?: boolean;
}) {
  if (patch.content.type === "unchanged") return null;
  return (
    <section aria-label={hideHeading ? label : undefined}>
      {hideHeading ? null : <h4>{label}</h4>}
      {patch.content.type === "patch" ? <SourceCode label={label} {...patchLines(patch.content.value)} />
        : <p>{patch.content.type === "metadata_only" ? "The file’s metadata changed. Its text is unchanged."
          : fileTextOmission[patch.content.value]}</p>}
    </section>
  );
}
