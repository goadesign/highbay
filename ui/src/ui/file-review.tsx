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

// FileReviewRows shows each name and its parent path without treating a page as a folder.
export function FileReviewRows({ label, files, disabled, onOpen }: {
  label: string;
  files: readonly FileReviewEntry[];
  disabled: boolean;
  onOpen: (key: string, opener: HTMLButtonElement) => void;
}) {
  return <ul className="file-review-rows" aria-label={label}>
    {files.map((file) => {
      const slash = file.name.lastIndexOf("/");
      const basename = file.name.slice(slash + 1);
      const dot = basename.lastIndexOf(".");
      return <li className="file-review-row" key={file.key}>
        <LinkButton variant="text" data-file-key={file.key} aria-label={`Open ${file.name}`} disabled={disabled}
          onClick={(event) => onOpen(file.key, event.currentTarget)}>
          <code className="file-review-name">
            {dot <= 0 ? basename : <>{basename.slice(0, dot)}<span>{basename.slice(dot)}</span></>}
          </code>
          {slash < 0 ? null : <code className="file-review-parent" aria-hidden="true">{file.name.slice(0, slash + 1)}</code>}
        </LinkButton>
        {file.status === undefined ? null : <span className="file-review-kind">{file.status}</span>}
      </li>;
    })}
  </ul>;
}

// FileReviewPager keeps navigation buttons mounted for any multi-page list,
// even while a read leaves neither direction available.
export function FileReviewPager({ range, navigation }: {
  range: string;
  navigation?: {
    busy: boolean;
    onPrevious?: () => void;
    onNext?: () => void;
  };
}) {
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

// FileReviewVersions keeps the selected file visible while replacing its active version.
export function FileReviewVersions({ detail, name }: { detail: FileChangeDetail; name: string }) {
  return <Tabs.Root defaultValue="diff">
    <Tabs.List aria-label="File versions" className="file-review-version-tabs">
      <Tabs.Trigger value="diff" className="ui-button" data-variant="secondary">Diff</Tabs.Trigger>
      <Tabs.Trigger value="before" className="ui-button" data-variant="secondary">Before</Tabs.Trigger>
      <Tabs.Trigger value="after" className="ui-button" data-variant="secondary">After</Tabs.Trigger>
    </Tabs.List>
    <Tabs.Content value="diff" className="file-review-version">
      <FileComparison label="Proposed change" patch={detail.patch} />
    </Tabs.Content>
    <Tabs.Content value="before" className="file-review-version">
      <FileVersion name={`Before: ${name}`} version={detail.before} absent="This file is added." />
    </Tabs.Content>
    <Tabs.Content value="after" className="file-review-version">
      <FileVersion name={`After: ${name}`} version={detail.after} absent="This file is removed." />
    </Tabs.Content>
  </Tabs.Root>;
}
