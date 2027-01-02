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
  if (point.timed_out) {
    const { value: observed } = await until(tab, `(() => {
      const target = ${control};
      const bounds = target?.getBoundingClientRect();
      const hit = bounds && document.elementFromPoint(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
      const describe = element => element && { tag: element.tagName, id: element.id, className: element.getAttribute("class") };
      return { viewport: [innerWidth, innerHeight], control: bounds?.toJSON(), disabled: target?.disabled,
        inert: !!target?.closest("[inert]"), hit: describe(hit), focus: describe(document.activeElement) };
    })()`);
    throw new Error(`${label} was not reachable: ${JSON.stringify(observed)}`);
  }
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...point.value, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
}

module.exports = { clickControl };
