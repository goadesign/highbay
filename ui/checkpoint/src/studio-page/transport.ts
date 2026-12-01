// transport.ts names how the views page sends one operation to the server
// and what comes back: the decoded result, or why there is none (the
// session ended, the server refused, the server did not answer, or the
// page stopped the request). The page's send implements it; the Studio's
// page code only calls it.

import type { OperationName, Operations, ServerFailure } from "../types";

// Failure says why an operation has no result. body is the server's
// declared error when it sent one.
export interface Failure {
  kind: "session" | "server" | "network" | "aborted";
  status: number;
  message: string;
  body?: ServerFailure;
}

// Outcome is the result of one operation, or its failure.
export type Outcome<T> = { ok: true; result: T } | ({ ok: false } & Failure);

// Transport sends one operation with its request and returns its outcome.
// signal stops a read the page no longer needs.
export type Transport = <K extends OperationName>(
  op: K,
  request: Operations[K]["request"],
  signal?: AbortSignal
) => Promise<Outcome<Operations[K]["result"]>>;
