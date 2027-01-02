"use strict";

// clickControl sends a trusted click at a reachable control so Chrome treats
// the resulting pane movement as input-driven when it measures layout shifts.
async function clickControl(tab, until, control, label) {
  const point = await until(tab, `(() => {
    const target = ${control};
    if (target == null) return null;
    const bounds = target.getBoundingClientRect();
    const x = bounds.left + bounds.width / 2;
    const y = bounds.top + bounds.height / 2;
    return target.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
  })()`);
  if (point.timed_out) throw new Error(`${label} was not reachable`);
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...point.value, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
}

module.exports = { clickControl };
