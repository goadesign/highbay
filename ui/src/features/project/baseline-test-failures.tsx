// Named failures and their retained output in the original baseline check.
import React from "react";
import { Button, Icon, LinkButton } from "../../ui";
import type { BaselineFailureList } from "../../domain/adoption";
import type { BaselineTestFailure } from "../../types";

export function BaselineTestFailures({ evidence, disabled, returned, onLoad, onRead, onSource }: {
  evidence: BaselineFailureList;
  disabled: boolean;
  returned?: Pick<BaselineTestFailure, "package" | "test">;
  onLoad: () => void;
  onRead: (failure: BaselineTestFailure, cursor: string, opener: HTMLButtonElement) => void;
  onSource: (failure: BaselineTestFailure, opener: HTMLButtonElement) => void;
}) {
  const { page, loading, error } = evidence;
  const packages = new Map<string, BaselineTestFailure[]>();
  for (const failure of page?.failures ?? []) {
    const rows = packages.get(failure.package);
    if (rows === undefined) packages.set(failure.package, [failure]);
    else rows.push(failure);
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
        <ul className="baseline-test-failure-list">
          {Array.from(packages, ([pkg, failures]) => (
            <li key={pkg}>
              <h4><CodeIdentifier value={pkg} /></h4>
              <ul>
                {failures.map((failure) => {
                  const cursor = failure.output_cursor;
                  return (
                    <li key={failure.test}
                      data-returned={returned?.package === pkg && returned.test === failure.test ? true : undefined}>
                      {cursor === undefined ? <>
                        <CodeIdentifier value={failure.test} />
                        <LinkButton variant="text" disabled={disabled}
                          aria-label={`View source for ${failure.test} in ${pkg}`}
                          onClick={(event) => onSource(failure, event.currentTarget)}>
                          View source
                        </LinkButton>
                      </> : (
                        <LinkButton variant="text" disabled={disabled}
                          aria-label={`Read output for ${failure.test} in ${pkg}`}
                          onClick={(event) => onRead(failure, cursor, event.currentTarget)}>
                          <CodeIdentifier value={failure.test} /> <Icon name="chevron" />
                        </LinkButton>
                      )}
                    </li>
                  );
                })}
              </ul>
            </li>
          ))}
        </ul>
      )}
      {page?.next_cursor === undefined && error === null ? null : (
        <Button variant="secondary" disabled={disabled || loading} onClick={onLoad}>
          {loading ? "Loading…" : error === null ? "Load more failed tests" : "Try again"}
        </Button>
      )}
    </section>
  );
}

// CodeIdentifier wraps at slashes and underscores while preserving the exact
// text for selection and copying.
export function CodeIdentifier({ value }: { value: string }) {
  return <code>{value.split(/([/_])/).map((part, index) => (
    part === "/" || part === "_" ? <React.Fragment key={index}>{part}<wbr /></React.Fragment> : part
  ))}</code>;
}
