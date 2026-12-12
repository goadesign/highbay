import { useState } from "react";

// Keep the rows a person is reading in order, append arrivals, and drop rows
// that are gone. Store only their IDs until the list closes.
export function useOpenListOrder<T extends object>(
  open: boolean, items: readonly T[], itemID: (item: T) => string,
): readonly T[] {
  const [visibleIDs, setVisibleIDs] = useState<string[]>([]);
  if (!open) {
    if (visibleIDs.length > 0) setVisibleIDs([]);
    return items;
  }

  const remaining = new Map(items.map(item => [itemID(item), item]));
  const nextIDs: string[] = [];
  const rows: T[] = [];
  for (const id of visibleIDs) {
    const item = remaining.get(id);
    if (item === undefined) continue;
    nextIDs.push(id);
    rows.push(item);
    remaining.delete(id);
  }
  if (remaining.size > 0 || nextIDs.length !== visibleIDs.length) {
    for (const [id, item] of remaining) {
      nextIDs.push(id);
      rows.push(item);
    }
    setVisibleIDs(nextIDs);
  }
  return rows;
}
