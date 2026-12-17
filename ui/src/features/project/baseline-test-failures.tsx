// Named failures and their retained output in the original baseline check.
import React, { useId } from "react";
import { Button, LinkButton } from "../../ui";
import type { BaselineFailureList } from "../../domain/adoption";

export function BaselineTestFailures({ evidence, disabled, onLoad, onRead }: {
  evidence: BaselineFailureList;
  disabled: boolean;
  onLoad: () => void;
  onRead: (cursor: string) => void;
}) {
  const heading = useId();
  const { page, loading, error } = evidence;
  return (
    <section className="baseline-test-failures" aria-labelledby={heading}>
      <h3 id={heading}>Failed tests</h3>
      {loading && page === null ? <p role="status">Loading failed tests…</p> : null}
      {error === null ? null : <p role="alert">{error}</p>}
      {page?.capture === "unavailable" ? <p>This check saved output without a failed-test list.</p> : null}
      {page?.capture === "partial" ? <p>This check saved an incomplete failed-test list.</p> : null}
      {page?.capture === "complete" && page.failures.length === 0 ? (
        <p>Go reported no named test failures. Read the check output below.</p>
      ) : null}
      {page === null || page.failures.length === 0 ? null : (
        <ul className="baseline-test-failure-list">
          {page.failures.map((failure) => {
            const cursor = failure.output_cursor;
            return (
              <li key={JSON.stringify([failure.package, failure.test])}>
                {cursor === undefined ? <code>{failure.test}</code> : (
                  <LinkButton variant="text" disabled={disabled}
                    aria-label={`Read output for ${failure.test} in ${failure.package}`}
                    onClick={() => onRead(cursor)}>
                    <code>{failure.test}</code>
                  </LinkButton>
                )}
                <code>{failure.package}</code>
              </li>
            );
          })}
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
