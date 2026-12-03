// removed-line.tsx lists, in one line, the items the change on screen
// removed from a part of the design: they are not in the design on screen,
// so a view names them rather than marking them where they were.

import React from "react";
import type { StudioChangeItem } from "../types";
import { Badge } from "../components/shadcn";
import { KIND_WORDS, MARK_TONES, MARK_WORDS } from "./change-marks";

// RemovedLine renders "Removed" and each removed item as "<kind>: <title>",
// or nothing when items is empty.
export function RemovedLine({ items }: { items: readonly StudioChangeItem[] }) {
  if (items.length === 0) {
    return null;
  }
  return (
    <p className="studio-removed" data-mark="removed">
      <Badge variant={MARK_TONES.removed}>{MARK_WORDS.removed}</Badge>{" "}
      {items.map((item) => KIND_WORDS[item.kind] + ": " + item.title).join(" · ")}
    </p>
  );
}
