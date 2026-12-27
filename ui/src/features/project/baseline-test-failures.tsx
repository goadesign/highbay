// Named failures and their retained output in the original baseline check.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button, Icon, LinkButton, PillSwitch, type ActionAvailability } from "../../ui";
import type { BaselineFailureList } from "../../domain/adoption";
import type { BaselineTestFailure } from "../../types";

// FailedBaselinePreview surfaces the first named failure inline on the
// failed-baseline card so the person can open its output and checked source
// in one click without duplicating View test results. When the page-1 read
// fails, it surfaces an alert with an explicit Try again control that preserves
// focus while retrying and hands focus to the recovered failure row. While
// Highbay reconnects, both controls keep focus and ignore presses.
export function FailedBaselinePreview({
  opID, preview, modulePath, availability, onEnsure, onRetry, onOpenTest,
}: {
  opID: string;
  preview?: BaselineFailureList;
  modulePath?: string;
  availability: ActionAvailability;
  onEnsure?: (opID: string) => void;
  onRetry?: (opID: string) => void;
  onOpenTest: (failure: BaselineTestFailure, opener: HTMLButtonElement) => void;
}) {
  const [retryPhase, setRetryPhase] = useState<"idle" | "requested" | "loading">("idle");
  const retryFocused = useRef(false);
  const firstTestRef = useRef<HTMLButtonElement>(null);
  const page = preview?.page;
  const loading = preview?.loading ?? false;
  const error = preview?.error ?? null;
  const failures = page?.failures ?? [];

  useEffect(() => {
    setRetryPhase("idle");
    retryFocused.current = false;
    onEnsure?.(opID);
  }, [opID, onEnsure]);

  useLayoutEffect(() => {
    if (retryPhase === "requested" && loading) {
      setRetryPhase("loading");
      return;
    }
    if ((retryPhase === "loading" && !loading) || (retryPhase === "requested" && page !== null && page !== undefined)) {
      setRetryPhase("idle");
      if (failures.length > 0 && retryFocused.current) {
        retryFocused.current = false;
        const active = document.activeElement;
        if (active === document.body || active === null) firstTestRef.current?.focus();
      } else if (error === null) {
        retryFocused.current = false;
      }
    }
  }, [retryPhase, loading, page, failures.length, error]);

  if (page === null || page === undefined) {
    if (error === null && !(retryPhase !== "idle" && loading)) return null;
    return (
      <div className="baseline-preview">
        <div className="baseline-preview-error">
          {error === null ? null : <p className="workspace-error" role="alert">Couldn’t load failed tests. {error}</p>}
          {onRetry === undefined ? null : (
            <LinkButton variant="text" availability={availability} aria-disabled={loading || undefined}
              aria-busy={loading || undefined}
              onFocus={() => { retryFocused.current = true; }}
              onBlur={() => { retryFocused.current = false; }}
              onClick={loading ? undefined : (event) => {
                retryFocused.current = event.currentTarget === document.activeElement;
                setRetryPhase("requested");
                onRetry(opID);
              }}>
              {loading ? "Loading…" : "Try again"}
            </LinkButton>
          )}
        </div>
      </div>
    );
  }
  if (failures.length === 0) return null;
  const first = failures[0];
  const shortPkg = shortBaselinePackage(first.package, modulePath);
  const extraCount = failures.length - 1;
  const otherPackages = new Set(failures.slice(1).map((item) => shortBaselinePackage(item.package, modulePath)));
  const moreText = page.next_cursor !== undefined
    ? extraCount > 0 ? `+ ${extraCount} or more failed tests` : "More failed tests recorded"
    : page.capture === "partial"
      ? extraCount > 0 ? `+ ${extraCount} more · other failures may not have been recorded` : "Other failures may not have been recorded"
    : extraCount === 0 ? undefined
      : otherPackages.size === 1 && !otherPackages.has(shortPkg)
        ? `+ ${extraCount} more in ${[...otherPackages][0]}`
        : `+ ${extraCount} more`;
  return (
    <div className="baseline-preview">
      <div className="baseline-preview-row">
        <LinkButton ref={firstTestRef} variant="quiet" availability={availability}
          aria-label={`View ${first.test} in ${first.package}`}
          onClick={(event) => onOpenTest(first, event.currentTarget)}>
          <span className="baseline-preview-name">
            <CodeIdentifier value={first.test} />
            <span className="baseline-preview-pkg">{shortPkg}</span>
          </span>
          <Icon name="chevron" />
        </LinkButton>
      </div>
      {moreText === undefined ? null : <p className="baseline-preview-more">{moreText}</p>}
    </div>
  );
}

// shortBaselinePackage formats a Go package path relative to the module when known.
function shortBaselinePackage(pkg: string, modulePath?: string): string {
  if (modulePath !== undefined && pkg.startsWith(`${modulePath}/`)) return `.${pkg.slice(modulePath.length)}`;
  if (pkg === modulePath) return ".";
  return pkg.slice(pkg.lastIndexOf("/") + 1);
}

// FailureActions keeps each saved result tied to the evidence and control that opened it.
interface FailureActions {
  availability?: ActionAvailability;
  disabled?: boolean;
  returned?: Pick<BaselineTestFailure, "package" | "test">;
  onOpen: (failure: BaselineTestFailure, opener: HTMLButtonElement) => void;
}

// ReportedFailure keeps the saved report's position when it appears under its root.
interface ReportedFailure {
  failure: BaselineTestFailure;
  index: number;
}

// BaselineTestFailures groups the saved rows using only the package and the
// root before the first slash. The rest of a Go test name remains literal.
export function BaselineTestFailures({ evidence, modulePath, onLoad, viewport, ...actions }: FailureActions & {
  evidence: BaselineFailureList;
  modulePath?: string;
  onLoad: () => void;
  viewport: React.RefObject<HTMLDivElement | null>;
}) {
  const { page, loading, error } = evidence;
  const load = useRef<HTMLButtonElement>(null);
  const [selectedPackage, setSelectedPackage] = useState<string>();
  const hasContinuation = page?.next_cursor !== undefined || error !== null;
  const complete = page?.capture === "complete" && !hasContinuation;
  const failures = page?.failures ?? [];
  const packages = new Map<string, Map<string, ReportedFailure[]>>();
  const shortNameCounts = new Map<string, number>();
  const shortName = (pkg: string) => pkg.slice(pkg.lastIndexOf("/") + 1);
  for (const [index, failure] of failures.entries()) {
    let roots = packages.get(failure.package);
    if (roots === undefined) {
      roots = new Map();
      packages.set(failure.package, roots);
      const name = shortName(failure.package);
      shortNameCounts.set(name, (shortNameCounts.get(name) ?? 0) + 1);
    }
    const [root] = failure.test.split("/", 1);
    const rows = roots.get(root);
    if (rows === undefined) roots.set(root, [{ failure, index }]);
    else rows.push({ failure, index });
  }
  const visiblePackages = [...packages].filter(([pkg]) => selectedPackage === undefined || selectedPackage === pkg);
  const packageLabel = (pkg: string) => {
    if (modulePath !== undefined && pkg.startsWith(`${modulePath}/`)) return `.${pkg.slice(modulePath.length)}`;
    if (pkg === modulePath) return ".";
    const short = shortName(pkg);
    return shortNameCounts.get(short) === 1 ? short : pkg;
  };
  return (
    <section className="baseline-test-failures" aria-label="Reported test failures">
      {loading && page === null ? <p role="status">Loading failed tests…</p> : null}
      {error === null ? null : <p role="alert">{error}</p>}
      {page?.capture === "unavailable" ? <p>A list of failed tests is unavailable.</p> : null}
      {page?.capture === "partial" && (failures.length === 0 ? (
        <p>Highbay didn’t capture a complete list of failed tests.</p>
      ) : (
        <p>{failures.length === 1 ? "This test failed." : "These tests failed."} Other failures may not have been recorded.</p>
      ))}
      {page?.capture === "complete" && page.failures.length === 0 ? (
        <p>Go did not identify an individual failed test.</p>
      ) : null}
      {complete && failures.length > 0 ? (
        <p>{failures.length} named {failures.length === 1 ? "failure" : "failures"} in {packages.size} {packages.size === 1 ? "package" : "packages"}</p>
      ) : null}
      {packages.size < 2 ? null : <PillSwitch label="Filter by package" options={[
        { key: "all-packages", label: "All packages", selected: selectedPackage === undefined, onSelect: () => setSelectedPackage(undefined) },
        ...Array.from(packages, ([pkg, roots]) => {
          const label = packageLabel(pkg);
          const count = Array.from(roots.values()).reduce((sum, rows) => sum + rows.length, 0);
          return { key: `package:${pkg}`, label: complete ? `${label} (${count})` : label,
            selected: pkg === selectedPackage, onSelect: () => setSelectedPackage(pkg) };
        }),
      ]} />}
      <BaselineFailureRows count={failures.length} viewport={viewport}
        load={load} hasContinuation={hasContinuation}>
        {visiblePackages.map(([pkg, roots]) => (
          <li key={pkg}>
            <h4><CodeIdentifier value={pkg} /></h4>
            <ul>
              {Array.from(roots, ([root, rows]) => (
                <BaselineFailureGroup key={root} root={root} packageLabel={packageLabel(pkg)} rows={rows} {...actions} />
              ))}
            </ul>
          </li>
        ))}
      </BaselineFailureRows>
      <Button ref={load} variant="secondary" availability={actions.availability} disabled={actions.disabled} busy={loading}
        data-exhausted={!hasContinuation || undefined} aria-disabled={!hasContinuation || undefined} onClick={onLoad}>
        {loading ? "Loading…" : !hasContinuation ? "All available failures loaded"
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
class BaselineFailureRows extends React.Component<BaselineFailureRowsProps, object, FailurePageFocus | null> {
  private readonly list = React.createRef<HTMLUListElement>();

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
      const rows = this.list.current?.querySelectorAll<HTMLElement>("[data-failure-index]") ?? [];
      // Grouping can put a later result above the first new recorded result.
      let firstNewRow: HTMLElement | undefined;
      let firstNewIndex = Infinity;
      for (const row of rows) {
        const index = Number(row.dataset.failureIndex);
        if (index < position.index || index >= firstNewIndex) continue;
        firstNewRow = row;
        firstNewIndex = index;
      }
      const next = firstNewRow?.querySelector("button");
      if (next != null) {
        next.focus();
        revealFailureRow(viewport, next);
      }
      return;
    }
    if (active !== position.control) return;
    const top = position.control.getBoundingClientRect().top - viewport.getBoundingClientRect().top;
    viewport.scrollTop += top - position.top;
  }

  render() {
    return this.props.count === 0 ? null : (
      <ul className="baseline-test-failure-list" ref={this.list}>{this.props.children}</ul>
    );
  }
}

// Keep a restored or newly focused result below its pinned package or parent heading.
export function revealFailureRow(viewport: HTMLElement, control: HTMLElement) {
  const group = control.closest(".baseline-failure-group");
  const packageRow = group?.closest(".baseline-test-failure-list > li");
  const context = group?.querySelector("h5") ?? packageRow?.querySelector("h4");
  const visible = viewport.getBoundingClientRect();
  const bounds = control.getBoundingClientRect();
  const top = Math.max(visible.top, context?.getBoundingClientRect().bottom ?? visible.top);
  if (bounds.top < top) viewport.scrollTop -= top - bounds.top;
  else if (bounds.bottom > visible.bottom) viewport.scrollTop += bounds.bottom - visible.bottom;
}

// BaselineFailureGroup labels related subtests while keeping every result openable.
function BaselineFailureGroup({ root, packageLabel, rows, availability, disabled, returned, onOpen }: FailureActions & {
  root: string;
  packageLabel: string;
  rows: ReportedFailure[];
}) {
  const grouped = rows.filter(({ failure }) => failure.test !== root).length > 1;
  return (
    <li className="baseline-failure-group" data-grouped={grouped || undefined}>
      {grouped ? (
        <h5><CodeIdentifier value={root} /><span>{packageLabel}</span></h5>
      ) : null}
      <ul>
        {rows.map(({ failure, index }) => {
          const { package: pkg, test } = failure;
          const name = grouped && test.startsWith(`${root}/`) ? test.slice(root.length + 1) : test;
          return (
            <li key={test} className="baseline-failure-row" data-failure-index={index}
              data-returned={returned?.package === pkg && returned.test === test ? true : undefined}>
              <LinkButton variant="quiet" availability={availability} disabled={disabled}
                aria-label={`View ${test} in ${pkg}`} onClick={(event) => onOpen(failure, event.currentTarget)}>
                <CodeIdentifier value={name} root={grouped || name === root ? undefined : root} />
                <Icon name="chevron" />
              </LinkButton>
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
