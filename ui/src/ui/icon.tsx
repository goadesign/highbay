// Workspace controls use a closed set of plain, decorative icons.
import React from "react";

const paths = {
  more: "M4 12h.01M12 12h.01M20 12h.01",
  copy: "M8 8h12v12H8zM4 16V4h12",
  paperclip: "m20 11.5-8.6 8.6a5 5 0 0 1-7.1-7.1l9.3-9.3a3.5 3.5 0 0 1 4.9 5L9.2 18a2 2 0 0 1-2.8-2.8l8.5-8.5",
  edit: "m14 7 3 3M4 20l4-1 12-12-3-3L5 16l-1 4Z",
  request: "M5 4h14a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9l-5 4V5a1 1 0 0 1 1-1ZM12 7v6M9 10h6",
  check: "m5 12 4 4L19 6",
  chevron: "m9 6 6 6-6 6",
  caret: "m6 9 6 6 6-6",
  info: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20Zm0-10v4m0-8h.01",
  warn: "m12 3 9 17H3L12 3Zm0 6v4m0 3h.01",
  pause: "M9 5v14M15 5v14",
  close: "m6 6 12 12M18 6 6 18",
  maximize: "M9 4H4v5m11-5h5v5M4 15v5h5m11-5v5h-5",
  restore: "M4 9h5V4m6 0v5h5M9 20v-5H4m11 5v-5h5",
  arrow: "M4 12h15m-6-6 6 6-6 6",
  back: "M20 12H5m6-6-6 6 6 6",
  search: "M21 21l-5-5m2-5a7 7 0 1 1-14 0 7 7 0 0 1 14 0Z",
  down: "M12 4v15m-6-6 6 6 6-6",
  message: "M5 4h14a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9l-5 4V5a1 1 0 0 1 1-1Z",
} as const;

// Icon supplies a shape while the surrounding control supplies its name.
export function Icon({ name }: { name: keyof typeof paths }) {
  return (
    <svg className="icon" data-icon={name} aria-hidden="true" viewBox="0 0 24 24" fill="none"
      stroke="currentColor" strokeWidth={name === "more" ? 3 : 1.8} strokeLinecap="round" strokeLinejoin="round">
      <path d={paths[name]} />
    </svg>
  );
}
