// Responses follow the exact terminal prompt or saved question the owner opened.
import type { PersonQuestionRequest, TeamRoleState, WorkspaceOverview } from "../../types";

export type ResponseTarget = { kind: "terminal"; handle: string } | { kind: "question"; questionID: string };

export type ResponseItem =
  | { kind: "terminal"; key: string; role: TeamRoleState; prompt: Extract<TeamRoleState["agent_state"], { type: "needs_terminal_input" }>["value"] }
  | { kind: "question"; key: string; question: PersonQuestionRequest };

type Confirmation = "working" | "answered";

interface OpenResponse {
  item: ResponseItem;
  turn: number;
  armedAt: number;
  position: number;
  opener: HTMLElement | null;
  scrollTop: number;
  confirmation?: Confirmation;
  advancing: boolean;
  available: boolean;
}

interface ResponseHost {
  stage: HTMLElement;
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

// createResponseController keeps one selection and one clock for all sources
// of terminal input. Superseded controls cannot send to another prompt.
export function createResponseController(host: ResponseHost) {
  let openResponse: OpenResponse | undefined;
  let items: ResponseItem[] = [];
  let turn = 0;
  let armTimer: number | undefined;
  let advanceTimer: number | undefined;
  let restore: (() => boolean) | undefined;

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
    const current = items.findIndex((item) => item.key === active.item.key);
    const item = items[current];
    if (item !== undefined && (active.item.kind !== "terminal" ||
        item.kind === "terminal" && sameTerminal(active.item.role, item.role))) {
      active.item = item;
      active.position = current;
      active.available = true;
      if (active.confirmation !== undefined && item.kind === "terminal") {
        clearAdvance(active);
        active.confirmation = undefined;
      }
      return;
    }
    active.available = false;
    if (active.item.kind !== "terminal") return;
    const original = active.item.role;
    const role = workspace.team.roles.find(({ handle }) => handle === original.handle);
    if (role !== undefined && sameTerminal(original, role) && role.agent_state.type === "working") {
      active.available = true;
      if (active.confirmation === undefined) confirm(active, "working");
    } else if (active.confirmation === "working") {
      clearAdvance(active);
      active.confirmation = undefined;
    }
  }

  function select(item: ResponseItem, opener: HTMLElement | null, automatic = false) {
    cancelTimers();
    host.beforeOpen?.();
    restore = undefined;
    const delay = automatic ? automaticInputDelay : explicitInputDelay;
    const visit: OpenResponse = {
      item, turn: ++turn, armedAt: window.performance.now() + delay,
      position: items.indexOf(item), opener, scrollTop: openResponse?.scrollTop ?? host.stage.scrollTop,
      advancing: false, available: true,
    };
    openResponse = visit;
    armTimer = window.setTimeout(() => {
      if (openResponse === visit) host.render();
    }, delay);
    if (item.kind === "question") host.openDraft(item.question);
    else host.render();
  }

  function open(target: ResponseTarget, opener: HTMLElement | null = null): boolean {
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
    const current = items.findIndex((item) => item.key === active.item.key);
    if (current < 0) return items[Math.min(direction > 0 ? active.position : Math.max(0, active.position - 1), items.length - 1)];
    if (items.length === 1) return undefined;
    return items[(current + direction + items.length) % items.length];
  }

  function move(direction: number) {
    const item = nextItem(direction);
    if (item !== undefined && host.canAct()) select(item, openResponse?.opener ?? null);
  }

  function confirm(active: OpenResponse, confirmation: Confirmation) {
    active.confirmation = confirmation;
    active.advancing = true;
    advanceTimer = window.setTimeout(() => {
      if (openResponse !== active || !active.advancing) return;
      const pane = document.activeElement?.closest("[data-detail-pane]");
      if (!host.canAct() || !pane?.querySelector("[data-response-pane]")) {
        stay();
        return;
      }
      const next = nextItem();
      if (next === undefined) close(true);
      else select(next, active.opener, true);
    }, confirmationTime);
  }

  function answerConfirmed(turn: number, questionID: string) {
    const active = openResponse;
    if (active?.turn !== turn || active.item.kind !== "question" || active.item.question.question_id !== questionID) return;
    confirm(active, "answered");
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
    if (active?.item.kind !== "terminal" || active.item.prompt.terminal !== "managed" || !active.available || !armed(visit)) return false;
    stay();
    return true;
  }

  function cancelTimers() {
    if (armTimer !== undefined) window.clearTimeout(armTimer);
    armTimer = undefined;
    if (openResponse !== undefined) clearAdvance(openResponse);
  }

  function close(automatic = false) {
    const active = openResponse;
    if (active === undefined) return;
    cancelTimers();
    openResponse = undefined;
    restore = () => {
      const heading = host.stage.querySelector<HTMLElement>("main .ui-question-card h2[tabindex='-1']") ??
        host.stage.querySelector<HTMLElement>("main h1:not(.highbay-visually-hidden)");
      const target = automatic || active.item.kind === "terminal" || active.opener?.checkVisibility() !== true
        ? heading : active.opener;
      host.stage.scrollTop = active.scrollTop;
      if (target === null) return false;
      if (target === heading && !target.hasAttribute("tabindex")) target.tabIndex = -1;
      target.focus({ preventScroll: true });
      const focused = document.activeElement === target;
      if (focused && automatic) {
        target.setAttribute("data-jump-highlight", "");
        target.addEventListener("blur", () => target.removeAttribute("data-jump-highlight"), { once: true });
      }
      return focused;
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
