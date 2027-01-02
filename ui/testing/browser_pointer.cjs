"use strict";

// clickControl waits for a reachable control to hold its bounds across two
// frames after the controls around it have stopped moving, then sends a trusted click.
async function clickControl(tab, until, control, label) {
  const point = await until(tab, `(async () => {
    const target = ${control};
    if (target == null) return null;
    const animating = () => {
      for (let element = target; element !== null; element = element.parentElement) {
        if (element.getAnimations().some(animation => Number.isFinite(animation.effect?.getComputedTiming().endTime) &&
            (animation.pending || animation.playState === "running"))) return true;
      }
      return false;
    };
    await new Promise(requestAnimationFrame);
    if (animating()) return null;
    const before = target.getBoundingClientRect();
    await new Promise(requestAnimationFrame);
    if (target !== (${control}) || animating()) return null;
    const bounds = target.getBoundingClientRect();
    if (before.left !== bounds.left || before.top !== bounds.top ||
        before.width !== bounds.width || before.height !== bounds.height) return null;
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
