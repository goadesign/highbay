// File review controls display one caller-owned page and preserve exact row keys.
import React, { useId, useLayoutEffect, useRef } from "react";
import { Tabs } from "radix-ui";
import type { FileChangeDetail } from "../types";
import { FileComparison, FileVersion } from "./file-text";
import { Button, LinkButton, type ActionAvailability } from "./primitives";

export interface FileReviewEntry {
  key: string;
  name: string;
  status?: string;
  nonRegular?: boolean;
  detail?: string;
}

// FileReviewRows labels consecutive files in the same folder while keeping page order.
// A grouped path that cannot open shows its name under that folder label, and
// keeps its full path as text for assistive technology. When selectedKey is
// supplied, the active row is highlighted distinctly from keyboard focus.
export function FileReviewRows({ label, files, selectedKey, disabled = false, availability, onOpen }: {
  label: string;
  files: readonly FileReviewEntry[];
  selectedKey?: string;
  disabled?: boolean;
  availability?: ActionAvailability;
  onOpen?: (key: string, opener: HTMLButtonElement) => void;
}) {
  const listID = useId();
  const selectable = selectedKey !== undefined;
  return <ul className="file-review-rows" data-selectable={selectable || undefined} aria-label={label}>
    {files.map((file, index) => {
      const parent = parentPath(file.name);
      const sameAsPrevious = parent !== "" && parentPath(files[index - 1]?.name) === parent;
      const sameAsNext = parent !== "" && parentPath(files[index + 1]?.name) === parent;
      const basename = file.name.slice(parent.length);
      const grouped = sameAsPrevious || sameAsNext;
      const selected = selectable && file.key === selectedKey;
      const withDetails = file.status !== undefined || file.detail !== undefined;
      const detailsID = withDetails ? `${listID}-file-${index}` : undefined;
      const details = <>
        {file.status === undefined ? null : <span className="file-review-kind">{file.status}</span>}
        {file.detail === undefined ? null : <span className="file-review-kind" data-file-detail>{file.detail}</span>}
      </>;
      return <li className="file-review-row" key={file.key}
        data-selected={selected || undefined}
        data-grouped-file={grouped ? (sameAsPrevious ? "sibling" : "head") : undefined}>
        {!sameAsPrevious && sameAsNext
          ? <code className="file-review-parent file-review-folder" aria-hidden="true">{parent}</code> : null}
        {file.nonRegular || onOpen === undefined ? (
          <>
            <code className="file-review-name" data-non-regular={file.nonRegular || undefined}>
              {grouped ? <><span className="highbay-visually-hidden">{parent}</span>{basename}</> : file.name}
            </code>
            {details}
          </>
        ) : (
          <LinkButton variant="text" data-file-key={file.key} aria-label={`Open ${file.name}`}
            aria-current={selected ? "true" : undefined}
            aria-describedby={detailsID} disabled={disabled} availability={availability}
            onClick={(event) => onOpen(file.key, event.currentTarget)}>
            <code className="file-review-name">{grouped ? basename : file.name}</code>
            {withDetails ? <span className="file-review-details" id={detailsID}>{details}</span> : null}
          </LinkButton>
        )}
      </li>;
    })}
  </ul>;
}

// FileReviewPager keeps navigation buttons mounted for any multi-page list,
// even while a read leaves neither direction available.
export function FileReviewPager({ offset, shown, total, matching = false, unit = "file", rangeRef, navigation }: {
  offset: number;
  shown: number;
  total: number;
  matching?: boolean;
  unit?: "file" | "path";
  rangeRef?: React.RefObject<HTMLParagraphElement | null>;
  navigation?: {
    busy: boolean;
    availability?: ActionAvailability;
    onPrevious?: () => void;
    onNext?: () => void;
  };
}) {
  const first = (offset + 1).toLocaleString();
  const last = (offset + shown).toLocaleString();
  const count = total.toLocaleString();
  const singular = matching ? "matching " + unit : unit;
  const plural = singular + "s";
  let range = `${count} ${total === 1 ? singular : plural}`;
  if (shown > 0 && shown < total) {
    const label = shown === 1 ? singular : plural;
    const position = shown === 1 ? first : `${first}–${last}`;
    range = `${label[0].toUpperCase()}${label.slice(1)} ${position} of ${count}`;
  }
  const previousDisabled = navigation?.busy === true || navigation?.onPrevious === undefined;
  const nextDisabled = navigation?.busy === true || navigation?.onNext === undefined;
  const next = useRef<HTMLButtonElement>(null);
  const previous = useRef<HTMLButtonElement>(null);
  const pageRange = useRef<HTMLParagraphElement>(null);
  // A response can exhaust the focused paging direction. A temporary loading
  // or reconnect state, or a focus move the reader made during the request,
  // leaves focus alone.
  useLayoutEffect(() => {
    if (navigation?.busy || navigation?.availability === "reconnecting" || navigation === undefined) return;
    const focused = document.activeElement;
    if ((previousDisabled && focused === previous.current) || (nextDisabled && focused === next.current)) {
      pageRange.current?.focus({ preventScroll: true });
    }
  }, [navigation, nextDisabled, previousDisabled]);

  return <div className="file-review-pager">
    <p ref={(node) => {
      pageRange.current = node;
      if (rangeRef !== undefined) rangeRef.current = node;
    }} role="status" tabIndex={-1}>{range}</p>
    {navigation === undefined ? null : <div className="workspace-actions">
      <Button ref={previous} variant="secondary" availability={navigation.availability}
        aria-disabled={previousDisabled || undefined} tabIndex={previousDisabled ? -1 : undefined}
        onClick={() => { if (!previousDisabled) navigation.onPrevious?.(); }}>Previous {unit}s</Button>
      <Button ref={next} variant="secondary" availability={navigation.availability}
        aria-disabled={nextDisabled || undefined} tabIndex={nextDisabled ? -1 : undefined}
        onClick={() => { if (!nextDisabled) navigation.onNext?.(); }}>Next {unit}s</Button>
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
