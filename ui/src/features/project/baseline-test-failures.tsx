// Named failures and their retained output in the original baseline check.
import React from "react";
import { Button, LinkButton } from "../../ui";
import type { BaselineFailureList } from "../../domain/adoption";
import type { BaselineTestFailure } from "../../types";

export function BaselineTestFailures({ evidence, disabled, onLoad, onRead, onSource }: {
  evidence: BaselineFailureList;
  disabled: boolean;
  onLoad: () => void;
  onRead: (cursor: string) => void;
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
      {packages.size === 0 ? null : <h3>Reported test failures</h3>}
      {loading && page === null ? <p role="status">Loading failed tests…</p> : null}
      {error === null ? null : <p role="alert">{error}</p>}
      {page?.capture === "unavailable" ? <p>A list of failed tests is unavailable.</p> : null}
      {page?.capture === "partial" ? <p>The failed-test list is incomplete.</p> : null}
      {page?.capture === "complete" && page.failures.length === 0 ? (
        <p>Go did not identify an individual failed test.</p>
      ) : null}
      {packages.size === 0 ? null : <p>Package errors may appear only in the check output.</p>}
      {packages.size === 0 ? null : (
        <ul className="baseline-test-failure-list">
          {Array.from(packages, ([pkg, failures]) => (
            <li key={pkg}>
              <h4><code>{pkg}</code></h4>
              <ul>
                {failures.map((failure) => {
                  const cursor = failure.output_cursor;
                  return (
                    <li key={failure.test}>
                      {cursor === undefined ? <code>{failure.test}</code> : (
                        <LinkButton variant="text" disabled={disabled}
                          aria-label={`Read output for ${failure.test} in ${pkg}`}
                          onClick={() => onRead(cursor)}>
                          <code>{failure.test}</code>
                        </LinkButton>
                      )}
                      <LinkButton variant="text" disabled={disabled}
                        aria-label={`View source for ${failure.test} in ${pkg}`}
                        onClick={(event) => onSource(failure, event.currentTarget)}>
                        View source
                      </LinkButton>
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
