// Responses follow the exact terminal prompt or saved question the owner opened.
import type { PersonQuestionRequest, TeamRoleState, WorkspaceOverview } from "../../types";
import { isVisibleTarget } from "../../ui";

export type ResponseTarget = { kind: "terminal"; handle: string } | { kind: "question"; questionID: string };
export type ResponseOpener = HTMLElement | (() => HTMLElement | null);

export type ResponseItem =
  | { kind: "terminal"; key: string; role: TeamRoleState; prompt: Extract<TeamRoleState["agent_state"], { type: "needs_terminal_input" }>["value"] }
  | { kind: "question"; key: string; question: PersonQuestionRequest };

type Confirmation = { kind: "working" } | { kind: "answered"; messageID: string };
type Resolution = Confirmation | { kind: "question_closed" | "terminal_changed" }
  | { kind: "terminal_quiet" | "terminal_ended"; role: TeamRoleState };

interface OpenResponse {
  item: ResponseItem;
  turn: number;
  armedAt: number;
  position: number;
  opener: ResponseOpener | null;
  reading: { address: string; top: number };
  resolution?: Resolution;
  advancing: boolean;
  available: boolean;
}

interface ResponseHost {
  workspace: HTMLElement;
  canAct: () => boolean;
  beforeOpen?: () => void;
  openDraft: (question: PersonQuestionRequest) => void;
  render: () => void;
}

const explicitInputDelay = 320;
const automaticInputDelay = 1000;
const confirmationTime = 1650;

function targetKey(target: ResponseTarget): string {
  return target.kind === "terminal" ? "terminal:" + target.handle : "question:" + target.questionID;
}

// responseItems preserves the server's order and excludes role recovery and
// design decisions. Each saved question remains separate from its role's prompt.
function responseItems(workspace: WorkspaceOverview): ResponseItem[] {
  const roles = new Map(workspace.team.roles.map((role) => [role.handle, role]));
  const items: ResponseItem[] = [];
  for (const { request } of workspace.waiting) {
    if (request.type === "person_question") {
      const question = request.value;
      items.push({ kind: "question", key: targetKey({ kind: "question", questionID: question.question_id }), question });
    } else if (request.type === "agent") {
      const role = roles.get(request.value.handle);
      if (role?.agent_state.type !== "needs_terminal_input") continue;
      items.push({ kind: "terminal", key: targetKey({ kind: "terminal", handle: role.handle }),
        role, prompt: role.agent_state.value });
    }
  }
  return items;
}

function sameTerminal(before: TeamRoleState, after: TeamRoleState): boolean {
  return after.has_terminal && before.handle === after.handle && before.terminal_managed === after.terminal_managed &&
    before.managed_terminal_ids.length === after.managed_terminal_ids.length &&
    before.managed_terminal_ids.every((id, index) => id === after.managed_terminal_ids[index]);
}

// workspaceScroller identifies the page body or the main stage above an open dock.
function workspaceScroller(workspace: HTMLElement): Element {
  const main = workspace.querySelector<HTMLElement>(":scope > main");
  for (const element of [main, document.body]) {
    if (element !== null && /^(auto|scroll)$/.test(document.defaultView?.getComputedStyle(element).overflowY ?? "")) return element;
  }
  return document.scrollingElement ?? document.documentElement;
}

// createResponseController keeps one selection and one clock for all sources
// of terminal input. Superseded controls cannot send to another prompt.
export function createResponseController(host: ResponseHost) {
  let openResponse: OpenResponse | undefined;
  let items: ResponseItem[] = [];
  let turn = 0;
  let armTimer: number | undefined;
  let advanceTimer: number | undefined;
  let restore: (() => boolean) | undefined;

  function indexOf(item: ResponseItem): number {
    return items.findIndex((candidate) => candidate.key === item.key &&
      (item.kind === "question" || candidate.kind === "terminal" && sameTerminal(item.role, candidate.role)));
  }

  function sync(workspace: WorkspaceOverview) {
    const fresh = responseItems(workspace);
    const active = openResponse;
    if (active === undefined) {
      items = fresh;
      return;
    }
    const byKey = new Map(fresh.map((item) => [item.key, item]));
    const known = new Set(items.map((item) => item.key));
    items = items.flatMap((item) => {
      const next = byKey.get(item.key);
      return next === undefined ? [] : [next];
    }).concat(fresh.filter((item) => !known.has(item.key)));
    const current = indexOf(active.item);
    const item = items[current];
    if (item !== undefined) {
      active.item = item;
      active.position = current;
      active.available = true;
      if (active.resolution?.kind !== "answered") {
        clearAdvance(active);
        active.resolution = undefined;
      }
      return;
    }
    active.available = false;
    if (active.item.kind === "question") {
      if (active.resolution?.kind !== "answered") active.resolution = { kind: "question_closed" };
      return;
    }
    const original = active.item.role;
    const role = workspace.team.roles.find(({ handle }) => handle === original.handle);
    active.available = role !== undefined && sameTerminal(original, role);
    const state = role?.agent_state;
    if (active.available && state?.type === "working") {
      if (active.resolution?.kind !== "working") confirm(active, { kind: "working" });
      return;
    }
    clearAdvance(active);
    if (role !== undefined && (state?.type === "recovery" || state?.type === "idle" && state.value.session === "stopped")) {
      active.resolution = { kind: "terminal_ended", role };
    } else if (role !== undefined && active.available) {
      active.resolution = { kind: "terminal_quiet", role };
    } else {
      active.resolution = { kind: "terminal_changed" };
    }
  }

  function select(item: ResponseItem, opener: ResponseOpener | null, automatic = false) {
    const address = document.location.href;
    const existingPlace = openResponse?.reading;
    const reading = existingPlace?.address === address ? existingPlace
      : { address, top: workspaceScroller(host.workspace).scrollTop };
    cancelTimers();
    host.beforeOpen?.();
    restore = undefined;
    const delay = automatic ? automaticInputDelay : explicitInputDelay;
    const visit: OpenResponse = {
      item, turn: ++turn, armedAt: window.performance.now() + delay,
      position: items.indexOf(item), opener, reading,
      advancing: false, available: true,
    };
    openResponse = visit;
    armTimer = window.setTimeout(() => {
      if (openResponse === visit) host.render();
    }, delay);
    if (item.kind === "question") host.openDraft(item.question);
    else host.render();
  }

  function open(target: ResponseTarget, opener: ResponseOpener | null = null): boolean {
    const item = items.find((candidate) => candidate.key === targetKey(target));
    if (item === undefined || !host.canAct()) return false;
    select(item, opener);
    return true;
  }

  function openFirst() {
    if (items[0] !== undefined && host.canAct()) select(items[0], null);
  }

  function nextItem(direction = 1): ResponseItem | undefined {
    const active = openResponse;
    if (active === undefined || items.length === 0) return undefined;
    const current = indexOf(active.item);
    if (current < 0) {
      const replacement = direction > 0 ? items.find((item) => item.key === active.item.key) : undefined;
      return replacement ?? items[Math.min(direction > 0 ? active.position : Math.max(0, active.position - 1), items.length - 1)];
    }
    if (items.length === 1) return undefined;
    return items[(current + direction + items.length) % items.length];
  }

  function move(direction: number) {
    const item = nextItem(direction);
    if (item !== undefined && host.canAct()) select(item, openResponse?.opener ?? null);
  }

  function confirm(active: OpenResponse, confirmation: Confirmation) {
    active.resolution = confirmation;
    active.advancing = true;
    advanceTimer = window.setTimeout(() => {
      if (openResponse !== active || !active.advancing) return;
      const pane = document.activeElement?.closest("[data-detail-pane]");
      if (!host.canAct() || !pane?.querySelector("[data-response-pane]")) {
        stay();
        return;
      }
      const next = nextItem();
      if (next === undefined) close("automatic");
      else select(next, active.opener, true);
    }, confirmationTime);
  }

  function answerConfirmed(turn: number, questionID: string, messageID: string) {
    const active = openResponse;
    if (active?.turn !== turn || active.item.kind !== "question" || active.item.question.question_id !== questionID) return;
    confirm(active, { kind: "answered", messageID });
    host.render();
  }

  function clearAdvance(active: OpenResponse) {
    if (advanceTimer !== undefined) window.clearTimeout(advanceTimer);
    advanceTimer = undefined;
    active.advancing = false;
  }

  function stay() {
    if (openResponse === undefined || !openResponse.advancing) return;
    clearAdvance(openResponse);
    host.render();
  }

  function armed(visit: number): boolean {
    const active = openResponse;
    return active?.turn === visit && host.canAct() && window.performance.now() >= active.armedAt;
  }

  function allowInput(visit: number): boolean {
    const active = openResponse;
    if (active?.item.kind !== "terminal" || active.item.prompt.terminal !== "managed" ||
        active.resolution?.kind === "terminal_ended" || !active.available || !armed(visit)) return false;
    stay();
    return true;
  }

  function cancelTimers() {
    if (armTimer !== undefined) window.clearTimeout(armTimer);
    armTimer = undefined;
    if (openResponse !== undefined) clearAdvance(openResponse);
  }

  function close(destination: "page" | "automatic" | "channel" = "page") {
    const active = openResponse;
    if (active === undefined) return;
    cancelTimers();
    openResponse = undefined;
    if (destination === "channel") {
      host.render();
      return;
    }
    const restoreReading = (opener: HTMLElement | null) => {
      const heading = host.workspace.querySelector<HTMLElement>("main .ui-question-card h2[tabindex='-1']") ??
        host.workspace.querySelector<HTMLElement>("main h1:not(.highbay-visually-hidden)");
      const target = isVisibleTarget(opener) ? opener : heading;
      if (active.reading.address === document.location.href) {
        workspaceScroller(host.workspace).scrollTop = active.reading.top;
      }
      if (target === null) return false;
      if (target === heading && !target.hasAttribute("tabindex")) target.tabIndex = -1;
      target.focus({ preventScroll: true });
      const focused = document.activeElement === target;
      if (focused && destination === "automatic") {
        target.setAttribute("data-jump-highlight", "");
        target.addEventListener("blur", () => target.removeAttribute("data-jump-highlight"), { once: true });
      }
      return focused;
    };
    restore = () => {
      if (destination === "automatic" || active.item.kind === "terminal") return restoreReading(null);
      const opener = active.opener;
      if (typeof opener !== "function") return restoreReading(opener);
      const previousFocus = document.activeElement;
      window.requestAnimationFrame(() => {
        if (openResponse === undefined && (document.activeElement === previousFocus || document.activeElement === document.body)) {
          restoreReading(opener());
        }
      });
      return true;
    };
    host.render();
  }

  function restoreFocus(): boolean {
    const returnFocus = restore;
    restore = undefined;
    return returnFocus?.() ?? false;
  }

  return { sync, open, openFirst, move, close, restoreFocus, stay, armed, allowInput, answerConfirmed, nextItem,
    current: () => openResponse, size: () => items.length };
}

export type ResponseController = ReturnType<typeof createResponseController>;
