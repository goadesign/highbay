// changes-model.ts sorts the project's changes for the Workstreams drawer:
// the change being built (or whose build passed and waits to be merged),
// the changes queued to be built in queue order, the changes waiting for
// the user's agreement, and the changes agreed and not queued, with where
// each one's latest verification stands. It reads the list the server
// returned (list_changes) and the open build's state (get_build) and
// invents nothing. Nothing here draws.

import type { ChangeBuild, ChangeList, ChangeListItem, LatestVerificationItem } from "../types";

// ChangeRow is one change as the drawer lists it.
export interface ChangeRow {
  readonly changeId: string;
  readonly summary: string;
  // error is why the queue could not start building this change, if it
  // could not.
  readonly error?: string;
  // verification says where the latest verification stands, if there was
  // one.
  readonly verification?: string;
}

// ChangeGroups are the changes of the project in the drawer's groups.
export interface ChangeGroups {
  // building is the change whose build is open, with when its build
  // started (the build is named by both when it is stopped). passed is true
  // once that build passed its checks: it waits to be merged. earlier is true
  // when that passed build is of a revision no longer in force, which can
  // no longer be approved or merged.
  readonly building?: ChangeRow & { readonly startedAt: string; readonly passed: boolean; readonly earlier: boolean };
  readonly queued: readonly ChangeRow[];
  readonly waiting: readonly ChangeRow[];
  readonly agreed: readonly ChangeRow[];
}

// changeGroups sorts the changes of the list: the open build, then every
// change the queue holds, in its order, then the others by their status. A
// change being built that is queued again (a newer revision of it waits)
// appears in both, so the queue shows exactly what the server will build
// next. A change the queue or the open build names but the list does not
// is shown by its ID. openBuild is the open build as get_build returned it,
// null while the page does not have it; it says whether the open build
// passed, and counts only when it is the very build the list names.
export function changeGroups(list: ChangeList, openBuild: ChangeBuild | null): ChangeGroups {
  const byId = new Map(list.changes.map((change) => [change.change_id, change]));
  const row = (changeId: string): ChangeRow => {
    const change = byId.get(changeId);
    return {
      changeId,
      summary: change?.summary ?? changeId,
      verification: change?.latest_verification === undefined ? undefined : verificationWords(change.latest_verification),
    };
  };
  const shown = new Set<string>();
  const open = list.open_build;
  const build = openBuild?.build;
  const passed =
    open !== undefined &&
    openBuild?.change_id === open.change_id &&
    build?.state === "started" &&
    build.started_at === open.started_at &&
    build.taking.state === "passed";
  // A passed build of a revision no longer in force cannot be approved or
  // merged: the user adopted a newer revision of the change.
  const earlier = passed && build?.state === "started" && !build.in_force;
  const building = open === undefined ? undefined : { ...row(open.change_id), startedAt: open.started_at, passed, earlier };
  if (open !== undefined) {
    shown.add(open.change_id);
  }
  const queued: ChangeRow[] = [];
  const inQueue = new Set<string>();
  for (const item of list.build_queue) {
    if (inQueue.has(item.change_id)) {
      continue;
    }
    inQueue.add(item.change_id);
    shown.add(item.change_id);
    queued.push(item.last_error === undefined ? row(item.change_id) : { ...row(item.change_id), error: item.last_error });
  }
  const rest = list.changes.filter((change) => !shown.has(change.change_id));
  const of = (status: ChangeListItem["status"]) =>
    rest.filter((change) => change.status === status).map((change) => row(change.change_id));
  return { building, queued, waiting: of("needs_confirmation"), agreed: of("confirmed") };
}

// moved returns the queue with the change at index moved by step (-1 up,
// +1 down), or undefined when it cannot move that way.
export function moved(queue: readonly string[], index: number, step: -1 | 1): string[] | undefined {
  const to = index + step;
  if (index < 0 || index >= queue.length || to < 0 || to >= queue.length) {
    return undefined;
  }
  const next = [...queue];
  [next[index], next[to]] = [next[to], next[index]];
  return next;
}

// verificationWords says where a verification stands; an outdated one says
// so.
function verificationWords(verification: LatestVerificationItem): string {
  const words = {
    running: "Being verified",
    passed: "Verified",
    failed: "Verification failed",
    not_completed: "Verification did not complete",
  }[verification.state];
  return verification.inputs_current ? words : words + " (outdated)";
}
