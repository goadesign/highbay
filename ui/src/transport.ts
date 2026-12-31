// The workspace sends only generated operations through this same-origin transport.
import { ROUTES, type OperationName, type Operations, type ServerFailure } from "./types";

// Failure says why an operation has no result. body is the server's
// declared error when it sent one.
export interface Failure {
  kind: "session" | "reload" | "server" | "network" | "aborted";
  status: number;
  message: string;
  body?: ServerFailure;
}

// Outcome is the result of one operation, or its failure.
export type Outcome<T> = { ok: true; result: T } | ({ ok: false } & Failure);

// PageBuild comes from this document, before the page contacts the server.
export interface PageBuild {
  digest: string;
  readPosts: ReadonlySet<string>;
}

// changedPageBuild refuses changes once a session has shown that the page
// belongs to another build. Its document names the structured POST reads.
export function changedPageBuild(page: PageBuild, op: OperationName): Failure | undefined {
  if (ROUTES[op].method === "GET" || page.readPosts.has(op)) return undefined;
  return {
    kind: "reload",
    status: 409,
    message: "Reload this page before sending changes. Copy unsaved text and keep any files to attach again.",
  };
}

// Transport sends one operation with its request and returns its outcome.
// signal stops a read the page no longer needs.
export type Transport = <K extends OperationName>(
  op: K,
  request: Operations[K]["request"],
  signal?: AbortSignal
) => Promise<Outcome<Operations[K]["result"]>>;

// retryableRead recognizes connection loss and HTTP responses reporting
// temporary service or gateway failures.
export function retryableRead(read: Failure): boolean {
  return read.kind === "network" || read.status === 502 || read.status === 503 || read.status === 504;
}

// serverDeclaresUnavailable recognizes the declared refusal a 503 carries when
// Highbay could not read what the operation needs; the operation did nothing.
export function serverDeclaresUnavailable(failure: Failure): boolean {
  return failure.status === 503 && failure.body !== undefined && "name" in failure.body &&
    failure.body.name === "unavailable";
}

// replyUnconfirmed reports that a sent change may still have taken effect:
// its reply was lost or stopped, the server reported success in a reply the
// page could not read, or the server failed without declaring that the
// operation did nothing. The caller reads the result again before saying what
// happened, and never sends the change again on its own.
export function replyUnconfirmed(failure: Failure): boolean {
  return failure.kind === "network" || failure.kind === "aborted" ||
    (failure.status >= 200 && failure.status < 300) ||
    (failure.status >= 500 && !serverDeclaresUnavailable(failure));
}

// send validates response bodies and returns the server's typed refusal when present.
export async function send<K extends OperationName>(
  page: PageBuild,
  session: string | null,
  op: K,
  request: Operations[K]["request"],
  signal?: AbortSignal,
): Promise<Outcome<Operations[K]["result"]>> {
  const route = ROUTES[op];
  const encoded = route.encode(request);
  const headers: Record<string, string> = { Accept: "application/json", "Highbay-UI-Build": page.digest };
  if (encoded.body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  if (session !== null) {
    headers.Authorization = "Bearer " + session;
  }
  let response: Response;
  let text: string;
  try {
    response = await fetch(encoded.path, {
      method: route.method,
      headers,
      body: encoded.body,
      signal,
      cache: "no-store",
      credentials: "omit",
      redirect: "error",
    });
    text = await response.text();
  } catch {
    if (signal?.aborted) {
      return { ok: false, kind: "aborted", status: 0, message: "The request was stopped." };
    }
    return {
      ok: false,
      kind: "network",
      status: 0,
      message: "The Highbay server did not answer. Check that highbay is still running.",
    };
  }
  let parsed: unknown = undefined;
  try {
    parsed = text === "" ? undefined : JSON.parse(text);
  } catch {
    parsed = undefined;
  }
  const { status } = response;
  if (status === route.success) {
    if (route.readHeaders !== undefined) parsed = route.readHeaders(response.headers, parsed);
    if ((text === "" || parsed !== undefined) && route.decode(parsed)) {
      return { ok: true, result: parsed };
    }
    return {
      ok: false,
      kind: "server",
      status,
      message: `The server's answer to ${op} did not match its declared result.`,
    };
  }
  const body = route.decodeFailure(status, parsed) ? parsed : undefined;
  const changedBuild = status === 409 && body !== undefined && "name" in body && body.name === "ui_build_changed";
  const fallbackMessage = status >= 500
    ? `Server error (HTTP ${status}).`
    : status >= 400 && status < 500
      ? `Request refused (HTTP ${status}).`
      : `Unexpected response (HTTP ${status}).`;
  return {
    ok: false,
    kind: status === 401 ? "session" : changedBuild ? "reload" : "server",
    status,
    message: body !== undefined ? body.message : fallbackMessage,
    body,
  };
}
