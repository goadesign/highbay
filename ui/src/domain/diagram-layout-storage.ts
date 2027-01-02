// One tab's unsaved diagram arrangements and their entries in browser storage.
//
// Every arrangement has its own entry, and an entry never changes. A move
// writes a new entry and then removes the one it continues. Removing an entry
// can therefore remove only the arrangement this tab showed, whatever another
// tab has written in the meantime.
import { draftKey, restoreStoredValue, saveStoredValue, storedKeys, storedValue } from "../browser-storage";
import {
  isSavedLayout, parseViewLayout, sameDiagram,
  type ArrangedDiagram, type DiagramArrangements, type DiagramLayoutDiscard, type DiagramLayoutDraft, type DrawnArrangement,
} from "./diagram-layout-draft";
import { isRecord } from "./model-items";

// DraftName is the part of an arrangement that its key names.
type DraftName = Pick<DiagramLayoutDraft, "commit" | "viewKey" | "id">;

// DrawnRecord is what this tab draws for one diagram. listed is true after the
// person picked it from the list of arrangements, which then stays available.
interface DrawnRecord {
  readonly edit: number;
  readonly draft: DiagramLayoutDraft | null;
  readonly listed: boolean;
}

// TabOnlyDraft is an arrangement the browser didn't store. earlier names the
// entries it continues. They stay until the arrangement is stored, saved or
// dropped, so that a reload loses the last move rather than all of them.
interface TabOnlyDraft {
  readonly draft: DiagramLayoutDraft;
  readonly earlier: readonly string[];
}

// diagramLayoutStoragePrefix starts the key of every arrangement in this
// project. Entries an earlier release wrote under "diagram-layout:" name no
// commit, so they are neither read nor removed.
export function diagramLayoutStoragePrefix(scope: string): string {
  return draftKey(scope, "diagram-layout-v2:");
}

// diagramLayoutStorageKey names one arrangement of one diagram of one commit.
export function diagramLayoutStorageKey(scope: string, name: DraftName): string {
  return diagramLayoutStoragePrefix(scope) + JSON.stringify([name.commit, name.viewKey, name.id]);
}

// keepDiagramLayouts holds what this tab draws for each diagram, plus the
// arrangements the browser refused to store. The others stay in the browser
// and are read again only when the page lists them.
export function keepDiagramLayouts(scope: string) {
  const prefix = diagramLayoutStoragePrefix(scope);
  const drawnByDiagram = new Map<string, DrawnRecord>();
  const tabOnly = new Map<string, TabOnlyDraft>();
  // unremoved holds the keys of finished entries the browser refused to remove.
  const unremoved = new Set<string>();
  // stored maps each entry's key to its arrangement's name. It is read again
  // after another tab writes and is otherwise kept up to date by this one.
  let stored: Map<string, DraftName> | undefined;
  let edits = 0;

  const keyOf = (draft: DiagramLayoutDraft) => diagramLayoutStorageKey(scope, draft);
  const entriesOf = (draft: DiagramLayoutDraft) => tabOnly.get(draft.id)?.earlier ?? [keyOf(draft)];

  function draw(diagram: ArrangedDiagram, draft: DiagramLayoutDraft | null, listed = false): DrawnRecord {
    const record = { edit: ++edits, draft, listed };
    drawnByDiagram.set(diagramKey(diagram), record);
    return record;
  }

  function remove(keys: readonly string[]) {
    for (const key of new Set([...unremoved, ...keys])) {
      if (saveStoredValue(key, null)) unremoved.delete(key);
      else unremoved.add(key);
      stored?.delete(key);
    }
  }

  // replace stores next and then removes the entries of the arrangement it
  // continues. If the browser refuses next, both stay: next in this tab, and
  // the earlier entry in the browser.
  function replace(previous: DiagramLayoutDraft | null, next: DiagramLayoutDraft) {
    const earlier = previous === null ? [] : entriesOf(previous);
    if (previous !== null) tabOnly.delete(previous.id);
    const { commit, viewKey, id } = next;
    if (saveStoredValue(keyOf(next), encodeDraft(next))) {
      stored?.set(keyOf(next), { commit, viewKey, id });
      remove(earlier);
    } else {
      tabOnly.set(id, { draft: next, earlier });
    }
  }

  // current follows the moves made since a control was drawn, so a second move
  // or a click before the next render acts on what the person sees.
  function current({ diagram, edit, draft }: DrawnArrangement): DiagramLayoutDraft | null {
    const record = drawnByDiagram.get(diagramKey(diagram));
    return record?.edit === edit ? record.draft : draft;
  }

  // unsaved lists every unsaved arrangement of a diagram, the newest first.
  function unsaved(diagram: ArrangedDiagram): DiagramLayoutDraft[] {
    const drawn = drawnByDiagram.get(diagramKey(diagram))?.draft;
    const held = Array.from(tabOnly.values()).filter(({ draft }) => sameDiagram(draft, diagram));
    const earlier = new Set(held.flatMap((entry) => entry.earlier));
    stored ??= new Map(storedKeys(prefix).flatMap((key) => {
      const name = unremoved.has(key) ? null : parseName(key.slice(prefix.length));
      return name === null ? [] : [[key, name] as const];
    }));
    const drafts = held.map(({ draft }) => draft);
    for (const [key, name] of stored) {
      if (!sameDiagram(name, diagram) || earlier.has(key)) continue;
      const draft = drawn?.id === name.id ? drawn : parseDraft(name, storedValue(key));
      if (draft !== null) drafts.push(draft);
    }
    return newestFirst(drafts);
  }

  // read returns what this tab draws for a diagram. The first time, a single
  // unsaved arrangement opens by itself. With several the saved layout opens,
  // because the page can't know which one the person wants.
  function read(diagram: ArrangedDiagram, savedLayoutJSON: string): DiagramArrangements {
    const all = unsaved(diagram);
    const pending = all.filter((draft) => !isSavedLayout(savedLayoutJSON, diagram.viewKey, draft.layout));
    const record = drawnByDiagram.get(diagramKey(diagram)) ??
      draw(diagram, pending.length > 1 ? null : pending[0] ?? all[0] ?? null);
    const others = pending.filter((draft) => draft.id !== record.draft?.id);
    return {
      drawn: { diagram, edit: record.edit, draft: record.draft },
      unsaved: newestFirst(record.draft === null ? others : [record.draft, ...others]),
      listed: others.length > 0 || (record.listed && record.draft !== null),
    };
  }

  // change records a move. It continues the arrangement on screen or starts
  // one from the saved layout.
  function change(drawn: DrawnArrangement, baseDigest: string, layout: string) {
    const previous = current(drawn);
    // Later moves keep the version the arrangement started from, so that
    // another change to the same diagram is noticed.
    const next: DiagramLayoutDraft = {
      ...drawn.diagram, id: crypto.randomUUID(), baseDigest: previous?.baseDigest ?? baseDigest, layout, changedAt: Date.now(),
    };
    replace(previous, next);
    const record = drawnByDiagram.get(diagramKey(drawn.diagram));
    if (record?.edit === drawn.edit) drawnByDiagram.set(diagramKey(drawn.diagram), { ...record, draft: next });
    else draw(drawn.diagram, next);
  }

  // rebase follows a save that wrote the arrangement saved. What the person has
  // moved since, in the same edit, now starts from the version it wrote. entries
  // are those that saved had when it was sent.
  function rebase(drawn: DrawnArrangement, saved: DiagramLayoutDraft, entries: readonly string[], baseDigest: string) {
    const record = drawnByDiagram.get(diagramKey(drawn.diagram));
    if (record?.edit === drawn.edit && record.draft !== null) {
      const next = { ...record.draft, id: crypto.randomUUID(), baseDigest };
      replace(record.draft, next);
      drawnByDiagram.set(diagramKey(drawn.diagram), { ...record, draft: next });
    }
    remove(entries);
    tabOnly.delete(saved.id);
  }

  // choose draws another arrangement, or the saved layout, and drops nothing.
  function choose(diagram: ArrangedDiagram, draft: DiagramLayoutDraft | null): number {
    return draw(diagram, draft, true).edit;
  }

  // drop removes the arrangement on screen and draws the saved layout.
  function drop(drawn: DrawnArrangement) {
    const draft = current(drawn);
    if (draft === null) return;
    remove(entriesOf(draft));
    clearDrawn(draft);
  }

  function clearDrawn(draft: DiagramLayoutDraft) {
    tabOnly.delete(draft.id);
    if (drawnByDiagram.get(diagramKey(draft))?.draft?.id === draft.id) draw(draft, null);
  }

  // Discard deletes the exact arrangement the toolbar showed. Each draft has
  // at most one stored entry, its own or the predecessor of a tab-only edit.
  function discard(drawn: DrawnArrangement): DiagramLayoutDiscard {
    const record = drawnByDiagram.get(diagramKey(drawn.diagram));
    const draft = record?.draft;
    if (record?.edit !== drawn.edit || draft === undefined || draft === null || draft.id !== drawn.draft?.id) return "changed";
    const held = tabOnly.get(draft.id);
    const [key] = entriesOf(draft);
    let raw: string | null = null;
    if (key !== undefined) {
      try {
        const storage = window.localStorage;
        raw = storage.getItem(key);
        if (held === undefined) {
          const saved = parseDraft(draft, raw);
          if (saved === null || encodeDraft(saved) !== encodeDraft(draft)) {
            stored = undefined;
            draw(draft, saved, record.listed);
            return "changed";
          }
        }
        storage.removeItem(key);
      } catch {
        return "blocked";
      }
      stored?.delete(key);
    }
    clearDrawn(draft);
    return { draft, restore: () => {
      if (key !== undefined && raw !== null) {
        const result = restoreStoredValue(key, raw);
        if (result !== "restored") return result;
        stored = undefined;
      }
      if (held !== undefined) tabOnly.set(draft.id, held);
      draw(draft, draft, record.listed);
      return "restored";
    } };
  }

  // storageChanged follows a write by another tab and reports whether it
  // concerns arrangements. A null key means that all browser data was cleared.
  // The arrangement on screen then stays in this tab. If only its own entry is
  // gone, another tab saved, dropped or continued it, and this tab draws the
  // saved layout, except for the arrangement it is saving itself.
  function storageChanged(key: string | null, saving: DrawnArrangement | null): boolean {
    if (key !== null && !key.startsWith(prefix)) return false;
    stored = undefined;
    for (const { edit, draft } of Array.from(drawnByDiagram.values())) {
      if (draft === null || tabOnly.has(draft.id) || storedValue(keyOf(draft)) !== null) continue;
      if (key === null || edit === saving?.edit) tabOnly.set(draft.id, { draft, earlier: [] });
      else draw({ commit: draft.commit, viewKey: draft.viewKey }, null);
    }
    return true;
  }

  return {
    read, unsaved, current, entriesOf, change, rebase, choose, drop, discard, storageChanged,
    isTabOnly: (draft: DiagramLayoutDraft) => tabOnly.has(draft.id),
    hasTabOnly: () => tabOnly.size > 0,
  };
}

function diagramKey({ commit, viewKey }: ArrangedDiagram): string {
  return JSON.stringify([commit, viewKey]);
}

function newestFirst(drafts: DiagramLayoutDraft[]): DiagramLayoutDraft[] {
  return drafts.sort((left, right) => right.changedAt - left.changedAt);
}

// encodeDraft stores the arrangement fields that are absent from its key.
function encodeDraft({ baseDigest, layout, changedAt }: DiagramLayoutDraft): string {
  return JSON.stringify({ baseDigest, layout, changedAt });
}

// parseName reads the diagram and arrangement that an entry's key names.
function parseName(raw: string): DraftName | null {
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed) || parsed.length !== 3) return null;
    const parts: readonly unknown[] = parsed;
    const [commit, viewKey, id] = parts;
    return typeof commit === "string" && typeof viewKey === "string" && typeof id === "string" ? { commit, viewKey, id } : null;
  } catch {
    return null;
  }
}

// parseDraft reads an entry's value and ignores one that isn't an arrangement.
function parseDraft(name: DraftName, raw: string | null): DiagramLayoutDraft | null {
  if (raw === null) return null;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!isRecord(parsed)) return null;
    const { baseDigest, layout, changedAt } = parsed;
    if (typeof baseDigest !== "string" || typeof layout !== "string" || typeof changedAt !== "number") return null;
    return parseViewLayout(layout) === null ? null : { ...name, baseDigest, layout, changedAt };
  } catch {
    return null;
  }
}
