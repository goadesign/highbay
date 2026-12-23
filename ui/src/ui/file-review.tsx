// File review controls display one caller-owned page and preserve exact row keys.
import React from "react";
import { Tabs } from "radix-ui";
import type { FileChangeDetail } from "../types";
import { FileComparison, FileVersion } from "./file-text";
import { Button, LinkButton } from "./primitives";

export interface FileReviewEntry {
  key: string;
  name: string;
  status?: string;
}

// FileReviewRows labels consecutive files in the same folder while keeping page order.
export function FileReviewRows({ label, files, disabled, onOpen }: {
  label: string;
  files: readonly FileReviewEntry[];
  disabled: boolean;
  onOpen: (key: string, opener: HTMLButtonElement) => void;
}) {
  return <ul className="file-review-rows" aria-label={label}>
    {files.map((file, index) => {
      const parent = parentPath(file.name);
      const sameAsPrevious = parent !== "" && parentPath(files[index - 1]?.name) === parent;
      const sameAsNext = parent !== "" && parentPath(files[index + 1]?.name) === parent;
      const basename = file.name.slice(parent.length);
      const dot = basename.lastIndexOf(".");
      return <li className="file-review-row" key={file.key}>
        {!sameAsPrevious && sameAsNext
          ? <code className="file-review-parent file-review-folder" aria-hidden="true">{parent}</code> : null}
        <LinkButton variant="text" data-file-key={file.key} aria-label={`Open ${file.name}`} disabled={disabled}
          onClick={(event) => onOpen(file.key, event.currentTarget)}>
          <code className="file-review-name">
            {dot <= 0 ? basename : <>{basename.slice(0, dot)}<span>{basename.slice(dot)}</span></>}
          </code>
          {parent === "" || sameAsPrevious || sameAsNext
            ? null : <code className="file-review-parent" aria-hidden="true">{parent}</code>}
        </LinkButton>
        {file.status === undefined ? null : <span className="file-review-kind">{file.status}</span>}
      </li>;
    })}
  </ul>;
}

// FileReviewPager keeps navigation buttons mounted for any multi-page list,
// even while a read leaves neither direction available.
export function FileReviewPager({ offset, shown, total, matching = false, navigation }: {
  offset: number;
  shown: number;
  total: number;
  matching?: boolean;
  navigation?: {
    busy: boolean;
    onPrevious?: () => void;
    onNext?: () => void;
  };
}) {
  const first = (offset + 1).toLocaleString();
  const last = (offset + shown).toLocaleString();
  const count = total.toLocaleString();
  const files = matching ? "matching files" : "files";
  const oneFile = matching ? "matching file" : "file";
  let range = `${count} ${total === 1 ? oneFile : files}`;
  if (shown > 0 && shown < total) {
    range = shown === 1
      ? `${matching ? "Matching file" : "File"} ${first} of ${count}`
      : `${matching ? "Matching files" : "Files"} ${first}–${last} of ${count}`;
  }
  const previousDisabled = navigation?.busy === true || navigation?.onPrevious === undefined;
  const nextDisabled = navigation?.busy === true || navigation?.onNext === undefined;
  return <div className="file-review-pager">
    <p role="status">{range}</p>
    {navigation === undefined ? null : <div className="workspace-actions">
      <Button variant="secondary" aria-disabled={previousDisabled} tabIndex={previousDisabled ? -1 : undefined}
        onClick={() => { if (!previousDisabled) navigation.onPrevious?.(); }}>Previous files</Button>
      <Button variant="secondary" aria-disabled={nextDisabled} tabIndex={nextDisabled ? -1 : undefined}
        onClick={() => { if (!nextDisabled) navigation.onNext?.(); }}>Next files</Button>
    </div>}
  </div>;
}

export interface FileReviewTab {
  id: string;
  label: string;
  content: React.ReactNode;
}

// FileReviewTabs shows one version or comparison at a time.
export function FileReviewTabs({ tabs }: { tabs: readonly [FileReviewTab, ...FileReviewTab[]] }) {
  return <Tabs.Root defaultValue={tabs[0].id}>
    <Tabs.List aria-label="File versions" className="file-review-version-tabs">
      {tabs.map(({ id, label }) => <Tabs.Trigger key={id} value={id} className="ui-button" data-variant="secondary">
        {label}
      </Tabs.Trigger>)}
    </Tabs.List>
    {tabs.map(({ id, content }) => <Tabs.Content key={id} value={id} className="file-review-version">
      {content}
    </Tabs.Content>)}
  </Tabs.Root>;
}

// FileReviewVersions displays the patch and the exact two committed versions.
export function FileReviewVersions({ detail, name, diffLabel = "Proposed change" }: {
  detail: FileChangeDetail;
  name: string;
  diffLabel?: string;
}) {
  return <FileReviewTabs tabs={[
    { id: "diff", label: "Diff", content: <FileComparison label={diffLabel} patch={detail.patch} /> },
    { id: "before", label: "Before", content: <FileVersion name={`Before: ${name}`} version={detail.before} absent="This file is added." /> },
    { id: "after", label: "After", content: <FileVersion name={`After: ${name}`} version={detail.after} absent="This file is removed." /> },
  ]} />;
}

// parentPath keeps the complete display path of the file's containing folder.
function parentPath(name = ""): string {
  return name.slice(0, name.lastIndexOf("/") + 1);
}
