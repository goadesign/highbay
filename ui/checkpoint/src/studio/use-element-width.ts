// use-element-width.ts tells a component how wide one of its elements is, so
// that it can choose an arrangement for the room it has.

import { useLayoutEffect, useState } from "react";
import type React from "react";

// useElementWidth returns the width of the element, kept current as it is
// resized. It is 0 until the element is laid out.
export function useElementWidth(ref: React.RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) {
      return;
    }
    setWidth(element.clientWidth);
    const observer = new ResizeObserver(() => setWidth(element.clientWidth));
    observer.observe(element);
    return () => observer.disconnect();
  }, [ref]);
  return width;
}
