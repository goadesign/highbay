// Named failures and their retained output in the original baseline check.
import React, { Component, createRef, useId, useRef, useState } from "react";
import { Button, Icon, LinkButton } from "../../ui";
import type { BaselineFailureList } from "../../domain/adoption";
import type { BaselineTestFailure } from "../../types";

// FailureActions keeps each saved result tied to the evidence and control that opened it.
interface FailureActions {
  disabled: boolean;
  returned?: Pick<BaselineTestFailure, "package" | "test">;
  onRead: (failure: BaselineTestFailure, cursor: string, opener: HTMLButtonElement) => void;
  onSource: (failure: BaselineTestFailure, opener: HTMLButtonElement) => void;
}

// ReportedFailure keeps the saved report's position when it appears under its root.
interface ReportedFailure {
  failure: BaselineTestFailure;
  index: number;
}

// BaselineTestFailures groups the saved rows using only the package and the
// root before the first slash. The rest of a Go test name remains literal.
export function BaselineTestFailures({ evidence, onLoad, viewport, ...actions }: FailureActions & {
  evidence: BaselineFailureList;
  onLoad: () => void;
  viewport: React.RefObject<HTMLDivElement | null>;
}) {
  const { page, loading, error } = evidence;
  const load = useRef<HTMLButtonElement>(null);
  const hasContinuation = page?.next_cursor !== undefined || error !== null;
  const failures = page?.failures ?? [];
  const packages = new Map<string, Map<string, ReportedFailure[]>>();
  for (const [index, failure] of failures.entries()) {
    let roots = packages.get(failure.package);
    if (roots === undefined) {
      roots = new Map();
      packages.set(failure.package, roots);
    }
    const [root] = failure.test.split("/", 1);
    const rows = roots.get(root);
    if (rows === undefined) roots.set(root, [{ failure, index }]);
    else rows.push({ failure, index });
  }
  return (
    <section className="baseline-test-failures" aria-label="Reported test failures">
      {loading && page === null ? <p role="status">Loading failed tests…</p> : null}
      {error === null ? null : <p role="alert">{error}</p>}
      {page?.capture === "unavailable" ? <p>A list of failed tests is unavailable.</p> : null}
      {page?.capture === "partial" ? <p>The failed-test list is incomplete.</p> : null}
      {page?.capture === "complete" && page.failures.length === 0 ? (
        <p>Go did not identify an individual failed test.</p>
      ) : null}
      {packages.size === 0 ? null : (
        <BaselineFailureRows count={failures.length} viewport={viewport}
          load={load} hasContinuation={hasContinuation}>
          {Array.from(packages, ([pkg, roots], packageIndex) => (
            <li key={pkg}>
              <h4><CodeIdentifier value={pkg} /></h4>
              <ul>
                {Array.from(roots, ([root, rows], rootIndex) => (
                  <BaselineFailureGroup key={root} root={root} rows={rows} {...actions}
                    first={packageIndex === 0 && rootIndex === 0} />
                ))}
              </ul>
            </li>
          ))}
        </BaselineFailureRows>
      )}
      <Button ref={load} variant="secondary" disabled={actions.disabled}
        data-exhausted={!hasContinuation || undefined} aria-disabled={loading || !hasContinuation || undefined}
        onClick={loading || !hasContinuation ? undefined : onLoad}>
        {!hasContinuation ? "All available failures loaded" : loading ? "Loading…"
          : error === null ? "Load more failed tests" : "Try again"}
      </Button>
    </section>
  );
}

interface BaselineFailureRowsProps {
  count: number;
  viewport: React.RefObject<HTMLDivElement | null>;
  load: React.RefObject<HTMLButtonElement | null>;
  hasContinuation: boolean;
  children: React.ReactNode;
}

// FailurePageFocus retains either the current reading position or the first newly loaded report.
type FailurePageFocus =
  | { kind: "row"; control: HTMLElement; top: number }
  | { kind: "continuation"; index: number };

// BaselineFailureRows preserves the focused result's place when a new page
// inserts a group heading or adds rows above it.
class BaselineFailureRows extends Component<BaselineFailureRowsProps, object, FailurePageFocus | null> {
  private readonly list = createRef<HTMLUListElement>();

  // Measure the current control immediately before React updates the list.
  getSnapshotBeforeUpdate(previous: BaselineFailureRowsProps): FailurePageFocus | null {
    const viewport = this.props.viewport.current;
    if (previous.count >= this.props.count || viewport === null) return null;
    const control = viewport.ownerDocument.activeElement;
    if (control !== null && control === this.props.load.current && !this.props.hasContinuation) {
      return { kind: "continuation", index: previous.count };
    }
    if (!(control instanceof HTMLElement) || !this.list.current?.contains(control)) return null;
    return { kind: "row", control, top: control.getBoundingClientRect().top - viewport.getBoundingClientRect().top };
  }

  // Keep a reader on the same row, or hand off focus before the exhausted action hides.
  componentDidUpdate(_previous: BaselineFailureRowsProps, _state: object, position?: FailurePageFocus | null) {
    const viewport = this.props.viewport.current;
    if (!position || viewport === null) return;
    const active = viewport.ownerDocument.activeElement;
    if (position.kind === "continuation") {
      if (active !== this.props.load.current) return;
      const row = this.list.current?.querySelector(`[data-failure-index="${position.index}"]`);
      if (!row) return;
      const control = row.closest("ul[hidden]") === null
        ? row.querySelector("button")
        : row.closest(".baseline-failure-group")?.querySelector<HTMLButtonElement>(":scope > button");
      control?.focus();
      return;
    }
    if (active !== position.control) return;
    const top = position.control.getBoundingClientRect().top - viewport.getBoundingClientRect().top;
    viewport.scrollTop += top - position.top;
  }

  render() {
    return <ul className="baseline-test-failure-list" ref={this.list}>{this.props.children}</ul>;
  }
}

// BaselineFailureGroup keeps each result mounted and keyed by its full name.
// A group that gains siblings stays open so its original row keeps focus.
function BaselineFailureGroup({ root, rows, first, disabled, returned, onRead, onSource }: FailureActions & {
  root: string;
  rows: ReportedFailure[];
  first: boolean;
}) {
  const subtests = rows.filter(({ failure }) => failure.test !== root).length;
  const grouped = subtests > 1;
  const [open, setOpen] = useState(first || !grouped);
  const listID = useId();
  return (
    <li className="baseline-failure-group" data-grouped={grouped || undefined}>
      {grouped ? (
        <LinkButton variant="quiet" aria-expanded={open} aria-controls={listID}
          onClick={() => setOpen(!open)}>
          <Icon name="chevron" />
          <span>
            <CodeIdentifier value={root} />
            <small>{subtests} subtests loaded</small>
          </span>
        </LinkButton>
      ) : null}
      <ul id={listID} hidden={grouped && !open}>
        {rows.map(({ failure, index }) => {
          const cursor = failure.output_cursor;
          const { package: pkg, test } = failure;
          const name = grouped && test !== root ? test.slice(root.length + 1) : test;
          const identifier = <CodeIdentifier value={name} root={grouped || name === root ? undefined : root} />;
          return (
            <li key={test} className="baseline-failure-row" data-failure-index={index}
              data-returned={returned?.package === pkg && returned.test === test ? true : undefined}>
              {cursor === undefined ? <>
                {identifier}
                <LinkButton variant="text" disabled={disabled}
                  aria-label={`View source for ${test} in ${pkg}`}
                  onClick={(event) => onSource(failure, event.currentTarget)}>
                  View source
                </LinkButton>
              </> : (
                <LinkButton variant="quiet" disabled={disabled}
                  aria-label={`Read output for ${test} in ${pkg}`}
                  onClick={(event) => onRead(failure, cursor, event.currentTarget)}>
                  {identifier} <Icon name="chevron" />
                </LinkButton>
              )}
            </li>
          );
        })}
      </ul>
    </li>
  );
}

// CodeIdentifier wraps at slashes and underscores while preserving the exact
// text for selection and copying.
export function CodeIdentifier({ value, root }: { value: string; root?: string }) {
  return root === undefined ? <code>{identifierParts(value)}</code> : (
    <code><strong>{identifierParts(root)}</strong><span>{identifierParts(value.slice(root.length))}</span></code>
  );
}

// identifierParts preserves delimiters while letting a long identifier wrap.
function identifierParts(value: string) {
  return value.split(/([/_])/).map((part, index) => (
    part === "/" || part === "_" ? <React.Fragment key={index}>{part}<wbr /></React.Fragment> : part
  ));
}
