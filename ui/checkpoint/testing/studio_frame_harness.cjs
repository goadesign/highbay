// studio_frame_harness.cjs opens the Studio test page in a real
// Chromium-family browser for internal/project/studio_frame_browser_test.go
// (build tag `browser`). It builds the page from ui/checkpoint/src/studio,
// then, for every lifecycle fixture at every viewport the Studio supports,
// loads the page, hands it the fixture as the server would send it, and
// reports what the browser drew: how long parsing and drawing took, whether
// anything overflows, how the stage is arranged, and what Split does.
//
// It first measures how long parsing and drawing take, with nothing else
// running in the browser. It then runs every other check on several pages
// at the same time, each in a window of its own.
//
// The page is a test page: it is built here, into the caller's folder, and
// is never part of checkpoint.html.
"use strict";

const fs = require("node:fs");
const path = require("node:path");
const { pathToFileURL } = require("node:url");
const esbuild = require("esbuild");
const { DevTools, openWindow, navigate, evaluate, setViewport, captureScreenshot } = require("./browser_harness.cjs");
const {
  FIRST_OPEN_DECISION,
  openInPanel,
  expectedSystem,
  systemView,
  expectedDoc,
  designDoc,
  expectedPreview,
  previewOption,
  stageChecks,
} = require("./studio_view_checks.cjs");
const { buildChecks } = require("./studio_build_checks.cjs");
const { cardChecks } = require("./studio_card_checks.cjs");
const { startChecks } = require("./studio_start_checks.cjs");
const { evidenceChecks } = require("./studio_evidence_checks.cjs");
const { draftChecks } = require("./studio_draft_checks.cjs");

const pageSource = path.resolve(__dirname, "..");

// VIEWPORTS lists the window sizes the Studio is designed for, widest first.
const VIEWPORTS = [
  [1720, 1000],
  [1440, 900],
  [1280, 820],
  [960, 800],
  [375, 812],
];

// LANES is how many pages the checks drive at the same time. The checks
// spend most of their time waiting for the browser to draw frames, which
// pages do side by side. Three pages keep the browser's work within the
// four processors of the hosted CI runner; a fourth saves little time.
const LANES = 3;

// buildPage writes the Studio test page to directory and returns its path.
// The page carries the views page's styles and the Studio's, and one script.
async function buildPage(directory) {
  const bundle = await esbuild.build({
    entryPoints: [path.join(pageSource, "src/studio/proto.tsx")],
    bundle: true,
    write: false,
    platform: "browser",
    format: "iife",
    target: ["es2020"],
    minify: true,
    define: { "process.env.NODE_ENV": '"production"' },
  });
  const styles = ["src/styles.css", "src/studio/studio.css"]
    .map((file) => fs.readFileSync(path.join(pageSource, file), "utf8"))
    .join("\n");
  const script = bundle.outputFiles[0].text.replace(/<\/script/gi, "<\\/script");
  const html = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <meta name="color-scheme" content="light dark" />
  <title>Highbay Studio (test page)</title>
  <style>
${styles}
html, body { margin: 0; }
  </style>
</head>
<body>
  <div id="studio-root"></div>
  <script>
${script}
  </script>
</body>
</html>
`;
  const file = path.join(directory, "studio.html");
  fs.writeFileSync(file, html);
  return file;
}

// DRAWN reads what the browser drew for the mounted fixture.
const DRAWN =
  "(" +
  function drawn() {
    const studio = document.querySelector(".studio");
    const bar = document.querySelector(".studio-bar");
    return {
      lifecycle: studio.dataset.lifecycle,
      surfaces: studio.dataset.surfaces,
      bar_height: bar.getBoundingClientRect().height,
      bar_overflow_x: bar.scrollWidth - bar.clientWidth,
      studio_height: studio.getBoundingClientRect().height,
      viewport_height: window.innerHeight,
      overflow_x: document.documentElement.scrollWidth - window.innerWidth,
      primary_buttons: document.querySelectorAll('[data-primary-action="true"]').length,
      // How far the primary button and the view tabs reach past what
      // shows them: more than zero means part of them is cut.
      primary_cut: [...document.querySelectorAll(".studio-primary")].reduce((cut, button) => {
        const box = button.getBoundingClientRect();
        return Math.max(cut, box.right - window.innerWidth, -box.left);
      }, 0),
      views_cut: [...document.querySelectorAll(".studio-views")].reduce(
        (cut, views) => Math.max(cut, views.scrollWidth - views.clientWidth),
        0
      ),
      has_split: document.querySelector(".studio-split") !== null,
      // The steps of the flow on screen: whether they are drawn as a
      // canvas, how many the list holds, and how many pairs of them
      // overlap.
      flow_drawn: (document.querySelector(".studio-flow-canvas") || { dataset: {} }).dataset.drawn || "",
      flow_steps: document.querySelectorAll("ol.studio-steps > li.studio-step").length,
      // How many steps the Tab key stops on: one, whatever their number.
      step_tab_stops: document.querySelectorAll('ol.studio-steps > li.studio-step[tabindex="0"]').length,
      overlapping_steps: (() => {
        const boxes = [...document.querySelectorAll("li.studio-step")].map((step) => step.getBoundingClientRect());
        let pairs = 0;
        boxes.forEach((a, i) =>
          boxes.slice(i + 1).forEach((b) => {
            if (a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom) {
              pairs += 1;
            }
          })
        );
        return pairs;
      })(),
      // The steps on the canvas whose line of who does it and what it does
      // through the contracts is cut short.
      cues_cut: [...document.querySelectorAll('.studio-flow-canvas[data-drawn="true"] li.studio-step')]
        .filter((step) => {
          const cues = step.querySelector(".studio-step-cues");
          return cues !== null && cues.scrollHeight > cues.clientHeight + 1;
        })
        .map((step) => step.dataset.stepKey),
      // Where the Flows view puts the flow and what awaits the user: its
      // layout ("docked" or "inline"), how far below the top of the stage
      // and of the Flows pane the canvas starts, whether the title of the
      // "Needs your decision" panel shows inside the window (null without
      // the panel), and whether the line that leads to it does (null when
      // it is not drawn).
      flows_layout: (document.querySelector(".studio-flows") || { dataset: {} }).dataset.layout || "",
      canvas_below_stage: (() => {
        const canvas = document.querySelector('.studio-flow-canvas[data-drawn="true"]');
        const stage = document.querySelector(".studio-stage");
        return canvas === null || stage === null ? null : canvas.getBoundingClientRect().top - stage.getBoundingClientRect().top;
      })(),
      canvas_below_pane: (() => {
        const canvas = document.querySelector('.studio-flow-canvas[data-drawn="true"]');
        const pane = document.querySelector('.studio-pane[data-view="flows"]');
        return canvas === null || pane === null ? null : canvas.getBoundingClientRect().top - pane.getBoundingClientRect().top;
      })(),
      panel_head_in_window: (() => {
        const head = document.querySelector(".studio-needs-you-head");
        if (head === null) {
          return null;
        }
        const box = head.getBoundingClientRect();
        return box.height > 0 && box.top >= 0 && box.bottom <= window.innerHeight;
      })(),
      jump_in_window: (() => {
        const jump = document.querySelector(".studio-queue-jump");
        if (jump === null || jump.getClientRects().length === 0) {
          return null;
        }
        const box = jump.getBoundingClientRect();
        return box.top >= 0 && box.bottom <= window.innerHeight;
      })(),
      // Whether the notices above the view scroll away with it: they are
      // inside what the user scrolls the view with, and out of sight once
      // that is scrolled to its end. False when the view runs past the
      // window with nothing the user can scroll; null when the view fits or
      // nothing is noticed above it.
      notices_scroll: (() => {
        const pane = document.querySelector(".studio-pane:not([hidden])");
        const notices = document.querySelector(".studio-notices");
        if (pane === null || notices === null) {
          return null;
        }
        const scrolls = (element) =>
          ["auto", "scroll"].includes(getComputedStyle(element).overflowY) && element.scrollHeight > element.clientHeight + 1;
        let scroller = pane;
        while (scroller !== null && !scrolls(scroller)) {
          scroller = scroller.parentElement;
        }
        if (scroller === null) {
          return pane.getBoundingClientRect().bottom > window.innerHeight + 1 ? false : null;
        }
        const was = scroller.scrollTop;
        scroller.scrollTop = scroller.scrollHeight;
        const away = scroller.contains(notices) && notices.getBoundingClientRect().bottom <= scroller.getBoundingClientRect().top + 1;
        scroller.scrollTop = was;
        return away;
      })(),
      errors: window.studioProto.errors.slice(),
    };
  }.toString() +
  ")()";

// MARKS reads the marks of the steps drawn on the canvas (needs approval,
// outcome, decision, review note, pending): how many there are, and how
// many are cut. A mark is cut when its own text is cut short, when it
// reaches outside something that hides what overflows it, or when it
// reaches outside its card; a decision, a review note or a pending change
// may hang up to 12px above or below the card, in the gap the layout leaves
// there.
const MARKS =
  "(" +
  function marks() {
    const all = [...document.querySelectorAll('.studio-flow-canvas[data-drawn="true"] li.studio-step [data-mark]')];
    const cut = all.filter((mark) => {
      const box = mark.getBoundingClientRect();
      const step = mark.closest("li.studio-step");
      const card = step.getBoundingClientRect();
      const outside = (around, slack) =>
        box.left < around.left - 0.5 ||
        box.right > around.right + 0.5 ||
        box.top < around.top - slack - 0.5 ||
        box.bottom > around.bottom + slack + 0.5;
      if (box.width === 0 || mark.scrollWidth > mark.clientWidth + 1 || outside(card, 12)) {
        return true;
      }
      for (let parent = mark.parentElement; parent !== step.parentElement; parent = parent.parentElement) {
        const style = getComputedStyle(parent);
        if ((style.overflowX !== "visible" || style.overflowY !== "visible") && outside(parent.getBoundingClientRect(), 0)) {
          return true;
        }
      }
      return false;
    });
    return { marks: all.length, cut: cut.map((mark) => mark.closest("li.studio-step").dataset.stepKey + ":" + mark.dataset.mark) };
  }.toString() +
  ")()";

// KEYBOARD uses the frame as someone without a pointer would and reports
// where the keyboard ends up: on a pane (which scrolls, so it must take
// focus), on a following step after the right arrow, on the same control
// after an arrow pressed on a control inside a step, clear of the names at
// the left of the canvas when it moves to a step that lay under them, on the
// next tab after the right arrow, and in the "Needs your decision" panel,
// on the open item it shows, after pressing the count of decisions left.
// Where the rail can be collapsed, it then presses the
// button on the rail's edge: whether that button shows whole, hanging over
// the rail's edge with nothing over it and over nothing of the rail, open
// and collapsed; whether pressing it collapses the rail, and again opens
// it, keeping the keyboard each time; and whether the keyboard is on it
// after the collapsed rail was reopened from its strip.
const KEYBOARD =
  "(" +
  function keyboard() {
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const facts = {};
    const pane = document.querySelector(".studio-pane:not([hidden])");
    if (pane) {
      pane.focus();
      facts.pane_takes_focus = document.activeElement === pane;
    }
    // The right arrow on the first step of a flow goes to a step that
    // follows it.
    const firstStep = document.querySelector("li.studio-step");
    if (firstStep) {
      firstStep.focus();
      firstStep.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
      const active = document.activeElement;
      facts.arrow_moves_step = active !== firstStep && active !== null && active.matches("li.studio-step");
      // An arrow pressed on a control inside a step stays on that control.
      const change = firstStep.querySelector(".studio-step-change");
      if (change) {
        change.focus();
        change.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
        facts.arrow_on_control_stays = document.activeElement === change;
      }
      // On the canvas, a step the keyboard moves to shows clear of the names
      // that stay at the left edge: the canvas is scrolled until the first
      // step lies half under them, then the keyboard moves to it.
      const names = document.querySelector(".studio-gutter-cell");
      const scroller = document.querySelector(".studio-flow-scroll");
      if (names && scroller) {
        document.activeElement.blur();
        scroller.scrollLeft = 120;
        facts.canvas_scrolls = scroller.scrollLeft > 0;
        firstStep.focus();
        facts.first_step_clear_of_names = firstStep.getBoundingClientRect().left >= names.getBoundingClientRect().right - 0.5;
      }
    }
    const firstTab = document.querySelector(".studio-tab");
    if (firstTab) {
      firstTab.focus();
      firstTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    }
    return settled()
      .then(() => {
        const tabs = [...document.querySelectorAll(".studio-tab")];
        if (tabs.length > 1) {
          facts.arrow_moves_tab = tabs[1].getAttribute("aria-selected") === "true" && document.activeElement === tabs[1];
          tabs[1].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
        }
        return settled();
      })
      .then(() => {
        const link = document.querySelector(".studio-status-link");
        if (!link) {
          return undefined;
        }
        link.click();
        return settled()
          .then(settled)
          .then(() => {
            // The keyboard is in the panel, on the item it shows, which is
            // open and on screen: its top shows inside what scrolls it, and
            // so does its bottom when it fits. A scroll offset is a whole
            // pixel, so an item aligned to a box that starts at a
            // fractional offset may sit up to one pixel off.
            const active = document.activeElement;
            const item = document.querySelector(
              '.studio-queue-item:not([hidden]) .studio-decision[data-open="true"], .studio-queue-item:not([hidden]) [data-review-note]'
            );
            const open = active !== null && active.closest(".studio-queue-detail") !== null && item !== null && active.contains(item);
            const box = (item || active).getBoundingClientRect();
            // What scrolls the item is the panel, the pane, or the stage when
            // it scrolls as one: the item shows inside every box around it
            // that scrolls, and inside the window.
            let shown = 0;
            let end = window.innerHeight;
            for (let around = (item || active).parentElement; around !== null; around = around.parentElement) {
              const style = getComputedStyle(around);
              if (style.overflowY !== "visible") {
                const bounds = around.getBoundingClientRect();
                shown = Math.max(shown, bounds.top);
                end = Math.min(end, bounds.bottom);
              }
            }
            facts.decisions_link_focuses_open_item =
              open && box.height > 0 && box.top >= shown - 1 && box.top < end && (box.height > end - shown || box.bottom <= end + 1);
            facts.decisions_link_page_scroll_y = window.scrollY;
          });
      })
      .then(() => {
        const toggle = document.querySelector(".studio-rail-toggle");
        if (!toggle) {
          return facts;
        }
        const studio = document.querySelector(".studio");
        // whole reports whether the button shows whole inside the window,
        // across the line between the stage and the rail, and is what the
        // browser finds at each edge of its box (nothing covers or cuts
        // it), without lying over the rail's title or its agents' initials.
        const whole = () => {
          const box = toggle.getBoundingClientRect();
          const rail = document.querySelector(".studio-rail").getBoundingClientRect();
          const inside =
            box.width > 0 && box.left >= 0 && box.right <= window.innerWidth && box.top >= 0 && box.bottom <= window.innerHeight;
          const hangs = box.left < rail.left && box.right > rail.left;
          const middle = { x: box.left + box.width / 2, y: box.top + box.height / 2 };
          const found = [
            [box.left + 2, middle.y],
            [box.right - 2, middle.y],
            [middle.x, box.top + 2],
            [middle.x, box.bottom - 2],
          ].every(([x, y]) => {
            const hit = document.elementFromPoint(x, y);
            return hit !== null && toggle.contains(hit);
          });
          const clear = [...document.querySelectorAll(".studio-team-title, .studio-role-initial")].every((element) => {
            const other = element.getBoundingClientRect();
            return other.right <= box.left || other.left >= box.right || other.bottom <= box.top || other.top >= box.bottom;
          });
          return inside && hangs && found && clear;
        };
        const wholeOpen = whole();
        toggle.focus();
        toggle.click();
        return settled()
          .then(() => {
            facts.rail_toggle_closes =
              studio.dataset.rail === "collapsed" &&
              document.activeElement === toggle &&
              toggle.getAttribute("aria-expanded") === "false";
            facts.rail_toggle_whole = wholeOpen && whole();
            toggle.click();
            return settled();
          })
          .then(() => {
            facts.rail_toggle_opens =
              studio.dataset.rail === "open" &&
              document.activeElement === toggle &&
              toggle.getAttribute("aria-expanded") === "true";
            toggle.click();
            return settled();
          })
          .then(() => {
            const strip = document.querySelector(".studio-team-strip");
            strip.focus();
            strip.click();
            return settled();
          })
          .then(() => {
            facts.rail_reopen_keeps_focus =
              studio.dataset.rail === "open" && document.activeElement === document.querySelector(".studio-rail-toggle");
            return facts;
          });
      });
  }.toString() +
  ")()";

// WALK starts "Step through" on the flow on screen, goes one moment
// forward, and stops. It reports the steps marked as happening at the first
// two moments, what the walk says at the first, how many moments it has,
// whether Back, the moment and its slider (where shown), Next and Stop sit
// on one row in that order with the example's picker, when offered, on the
// row above them, whether the step happening is brought into view, whether,
// at the last moment, Back, Next, Stop and the example's picker are still in
// view, the view does not scroll sideways, and the step happening shows
// clear of the controls, whether the first step does once the walk is back
// at its first moment, and whether stopping clears the marks.
const WALK =
  "(" +
  function walk() {
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const happening = () =>
      [...document.querySelectorAll('li.studio-step[data-walk="now"]')].map((step) => step.dataset.stepKey);
    // shown returns the part of the pane on screen: its box cut by every
    // box around it that scrolls (the pane itself, or the stage when it
    // scrolls as one) and by the window.
    const shown = () => {
      const pane = document.querySelector(".studio-pane:not([hidden])");
      const view = pane.getBoundingClientRect();
      let top = Math.max(view.top, 0);
      let bottom = Math.min(view.bottom, window.innerHeight);
      let left = Math.max(view.left, 0);
      let right = Math.min(view.right, window.innerWidth);
      for (let around = pane.parentElement; around !== null; around = around.parentElement) {
        const style = getComputedStyle(around);
        if (style.overflowY !== "visible" || style.overflowX !== "visible") {
          const box = around.getBoundingClientRect();
          top = Math.max(top, box.top);
          bottom = Math.min(bottom, box.bottom);
          left = Math.max(left, box.left);
          right = Math.min(right, box.right);
        }
      }
      return { top, bottom, left, right };
    };
    // clear reports whether the step happening shows in the view, clear of
    // the controls: what the browser shows just inside its top left corner
    // is the step.
    const clear = () => {
      const pane = shown();
      const step = document.querySelector('li.studio-step[data-walk="now"]');
      const box = step.getBoundingClientRect();
      const hit = document.elementFromPoint(Math.max(box.left, pane.left) + 12, Math.max(box.top, pane.top) + 12);
      return box.top >= pane.top - 0.5 && box.top < pane.bottom && hit !== null && step.contains(hit);
    };
    const start = document.querySelector(".studio-walk-start");
    if (!start) {
      return { offered: false };
    }
    start.click();
    return settled().then(() => {
      const facts = {
        offered: true,
        first: happening(),
        says: document.querySelector(".studio-walk-says").textContent,
        moments: Number(document.querySelector(".studio-walk-slider").max) + 1,
      };
      // The walk's moves, in the order they read, and the example's picker:
      // each drawn box, or null when not shown.
      const drawnBox = (selector) => {
        const element = document.querySelector(selector);
        const box = element === null ? null : element.getBoundingClientRect();
        return box === null || box.width === 0 ? null : box;
      };
      const moves = [".studio-walk-back", ".studio-walk-position", ".studio-walk-slider", ".studio-walk-next", ".studio-walk-stop"]
        .map(drawnBox)
        .filter((box) => box !== null);
      facts.moves_on_one_row =
        moves.length >= 4 &&
        moves.every((box, index) => index === 0 || (box.left >= moves[index - 1].right - 0.5 && box.top < moves[0].bottom && box.bottom > moves[0].top));
      const picker = drawnBox(".studio-walk-run");
      facts.picker_above = picker === null ? null : picker.bottom <= Math.min(...moves.map((box) => box.top)) + 0.5;
      document.querySelector(".studio-walk-next").click();
      return settled()
        .then(settled)
        .then(() => {
          facts.second = happening();
          const step = document.querySelector('li.studio-step[data-walk="now"]');
          const pane = shown();
          const box = step.getBoundingClientRect();
          // In view: its top left corner is inside the pane.
          facts.happening_in_view = box.left >= pane.left && box.left < pane.right && box.top >= pane.top && box.top < pane.bottom;
          // On to the last moment, as someone reading a long flow would.
          const forward = (left) => {
            if (left <= 0) {
              return settled().then(settled);
            }
            document.querySelector(".studio-walk-next").click();
            return settled().then(() => forward(left - 1));
          };
          return forward(facts.moments - 2);
        })
        .then(() => {
          const paneElement = document.querySelector(".studio-pane:not([hidden])");
          const pane = shown();
          const inside = (selector) => {
            const box = document.querySelector(selector).getBoundingClientRect();
            return (
              box.width > 0 &&
              box.top >= pane.top - 0.5 &&
              box.bottom <= pane.bottom + 0.5 &&
              box.left >= pane.left - 0.5 &&
              box.right <= pane.right + 0.5
            );
          };
          facts.controls_in_view =
            inside(".studio-walk-next") &&
            inside(".studio-walk-back") &&
            inside(".studio-walk-stop") &&
            (document.querySelector(".studio-walk-run") === null || inside(".studio-walk-run"));
          facts.no_sideways = paneElement.scrollWidth <= paneElement.clientWidth + 1;
          facts.last_clear = clear();
          // Back to the first moment, which scrolls the view back up.
          const back = (left) => {
            if (left <= 0) {
              return settled().then(settled);
            }
            document.querySelector(".studio-walk-back").click();
            return settled().then(() => back(left - 1));
          };
          return back(facts.moments - 1);
        })
        .then(() => {
          facts.first_clear = clear();
          document.querySelector(".studio-walk-stop").click();
          return settled();
        })
        .then(() => {
          facts.stopped = document.querySelector("li.studio-step[data-walk]") === null;
          return facts;
        });
    });
  }.toString() +
  ")()";

// ANSWER answers the decision the "Needs your decision" panel shows, opened
// from its first open row: it chooses the first option and presses Answer,
// while the page keeps the answer without replying; the page then refuses
// the answer, the user presses Answer again, and the page takes it. It
// reports whether the button waited for a choice, what the page was handed,
// what the decision says while the answer is sent, what it says and keeps
// once refused, how it stands once taken, and what the panel then shows
// (the next open item, or "" for its list) with the keyboard where.
const ANSWER =
  "(" +
  function answer() {
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const panel = document.querySelector('.studio-queue-item:not([hidden]) .studio-decision[data-decision-key][data-open="true"]');
    if (!panel) {
      return { offered: false };
    }
    const proto = window.studioProto;
    const button = () => panel.querySelector(".studio-decision-answer-button");
    const text = (selector) => (panel.querySelector(selector) || { textContent: "" }).textContent;
    const facts = { offered: true, waited_for_choice: button().disabled };
    proto.hold = true;
    panel.querySelector('input[type="radio"]').click();
    return settled()
      .then(() => {
        button().click();
        return settled();
      })
      .then(() => {
        facts.action = proto.actions.find((action) => action.startsWith("answer:")) || "";
        facts.says = text('[role="status"]');
        facts.form_hidden_while_sending = panel.querySelector(".studio-decision-form") === null;
        proto.settle("the design moved on");
        return settled().then(settled);
      })
      .then(() => {
        facts.says_refusal = text(".studio-decision-failure");
        const first = panel.querySelector('input[type="radio"]');
        facts.keeps_choice_after_refusal = first !== null && first.checked && button() !== null && !button().disabled;
        if (!facts.keeps_choice_after_refusal) {
          // The form is gone or locked: there is no second press to take.
          return undefined;
        }
        button().click();
        return settled().then(() => {
          proto.settle();
          return settled().then(settled);
        });
      })
      .then(() => {
        proto.hold = false;
        facts.answers_handed = proto.actions.filter((action) => action.startsWith("answer:")).length;
        facts.still_sending = panel.querySelector(".studio-decision-sending") !== null;
        facts.refusal_cleared = panel.querySelector(".studio-decision-failure") === null;
        const shown = document.querySelector('.studio-needs-you[data-view="detail"] .studio-queue-item:not([hidden])');
        facts.after_answer = shown === null ? "" : shown.dataset.item;
        const active = document.activeElement;
        facts.keyboard_after_answer = active === null ? "" : active.dataset.item || active.className;
        return facts;
      });
  }.toString() +
  ")()";

// GESTURE asks for the first step of the flow to be reworded: it opens the
// step's changes, chooses Reword, types new wording and sends, while the
// page keeps the change without replying. It reports whether the panel took
// the keyboard, what the page was handed, whether the step then says it
// awaits the Architect, and whether the keyboard came back to the step.
const GESTURE =
  "(" +
  function gesture() {
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const step = document.querySelector("li.studio-step");
    if (!step) {
      return { offered: false };
    }
    const facts = { offered: true };
    window.studioProto.hold = true;
    step.querySelector(".studio-step-change").click();
    return settled()
      .then(() => {
        const panel = document.querySelector(".studio-step-actions");
        facts.panel_takes_keyboard = panel !== null && panel.contains(document.activeElement);
        panel.querySelector('[data-change="reword"]').click();
        return settled();
      })
      .then(() => {
        const field = document.querySelector(".studio-step-actions-words");
        facts.starts_from_current_wording = field.value !== "";
        // Typed as a user types: through the element's own value setter,
        // then the event the page listens to.
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, "New wording");
        field.dispatchEvent(new Event("input", { bubbles: true }));
        return settled();
      })
      .then(() => {
        document.querySelector(".studio-step-actions-send").click();
        return settled();
      })
      .then(() => {
        facts.action = window.studioProto.actions.find((action) => action.startsWith("gesture:")) || "";
        facts.says_pending = step.textContent.includes("Pending Architect update");
        facts.keyboard_returns = document.activeElement === step;
        facts.panel_closed = document.querySelector(".studio-step-actions") === null;
        return facts;
      });
  }.toString() +
  ")()";

// PRESS_WHILE_PENDING presses the bar's button while the change GESTURE
// sent still awaits the Architect. It reports whether the button could be
// pressed and its label, what the bar then asked (the confirmation's words
// and whether it took the keyboard), how often the action went ahead
// (handed to the page, or the evidence sheet opened) before and after the
// user confirmed, and whether the confirmation closed.
const PRESS_WHILE_PENDING =
  "(" +
  function pressWhilePending() {
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const primary = document.querySelector(".studio-primary");
    const wentAhead = () =>
      window.studioProto.actions.filter((action) => action.startsWith("primary:")).length +
      (document.querySelector(".studio-evidence") === null ? 0 : 1);
    const facts = {
      pressable: primary !== null && primary.getAttribute("aria-disabled") !== "true",
      label: primary === null ? "" : primary.textContent,
    };
    if (!facts.pressable) {
      return facts;
    }
    primary.click();
    return settled().then(() => {
      const confirm = document.querySelector(".studio-pending-confirm");
      facts.confirm = confirm === null ? "" : confirm.textContent;
      facts.confirm_takes_keyboard = confirm !== null && confirm.contains(document.activeElement);
      facts.went_ahead_at_once = wentAhead();
      if (confirm === null) {
        return facts;
      }
      confirm.querySelectorAll("button")[1].click();
      return settled().then(() => {
        facts.went_ahead_after = wentAhead();
        facts.confirm_closed = document.querySelector(".studio-pending-confirm") === null;
        return facts;
      });
    });
  }.toString() +
  ")()";

// GESTURE_REFUSED has the page refuse the change GESTURE sent, and reports
// what the flow then says and whether the step still awaits the Architect.
const GESTURE_REFUSED =
  "(" +
  function refused() {
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const step = document.querySelector("li.studio-step");
    window.studioProto.settle("the Architect is not in the team");
    return settled()
      .then(settled)
      .then(() => {
        window.studioProto.hold = false;
        return {
          says_refusal: (document.querySelector(".studio-flow-refused") || { textContent: "" }).textContent,
          pending_after_refusal: step.textContent.includes("Pending Architect update"),
        };
      });
  }.toString() +
  ")()";

// expectedGesture returns, from a fixture, what rewording the first step of
// its first flow as "New wording" hands to the page, or "" without a step.
// The step is named by the key of its flow and its own.
function expectedGesture(studio) {
  const flow = studio.flows[0];
  const step = flow && flow.steps[0];
  return step
    ? "gesture:rename:step:" + flow.key + "/" + step.key + ":Reword the step \u201c" + step.summary + "\u201d as: New wording"
    : "";
}

// expectedAnswer returns, from a fixture, what answering the first open
// decision of its first flow with its first option hands to the page, or ""
// when no decision awaits the user; and the row of that decision in the
// panel under the flow (item).
function expectedAnswer(studio) {
  const flow = studio.flows[0];
  if (!flow) {
    return { action: "", item: "" };
  }
  const confirmed = new Set(
    studio.decision_answers.filter((answer) => answer.status === "confirmed").map((answer) => answer.decision_key)
  );
  const open = flow.decisions.find((decision) => !confirmed.has(decision.key));
  return open
    ? { action: "answer:" + open.key + ":" + open.options[0].label, item: "decision:" + flow.key + "/" + open.key }
    : { action: "", item: "" };
}

// expectedWalk returns, from a fixture, what the walk "Step through" starts
// on holds: the steps of its first two moments, what its first step shows,
// and how many moments it has. That walk is the first walk of an example the
// snapshot mentions, or the first walk without one when no walk has an
// example, as in step-through.ts.
function expectedWalk(studio) {
  const flow = studio.flows[0];
  if (!flow) {
    return { first: [], second: [], moments: 0, value: "" };
  }
  const ticks = studio.trace_ticks.filter((tick) => tick.flow_key === flow.key);
  if (ticks.length === 0) {
    return { first: [], second: [], moments: 0, value: "" };
  }
  const lead = ticks.find((tick) => (tick.example_key || "") !== "") || ticks[0];
  const same = (a, b) => (a || "") === (b || "");
  const run = ticks
    .filter((tick) => same(tick.example_key, lead.example_key) && same(tick.branch_label, lead.branch_label))
    .sort((a, b) => a.tick_index - b.tick_index);
  const keys = (tick) => (tick ? tick.steps.map((cue) => cue.step_key) : []);
  return { first: keys(run[0]), second: keys(run[1]), moments: run.length, value: run[0].steps[0].value_summary || "" };
}

// SPLIT presses Split and reads how the stage divides once the browser has
// laid it out again. When Split collapsed the rail to fit two views side by
// side, it then reopens the rail and reads how the stage divides with it.
const SPLIT =
  "(" +
  function split() {
    const studio = document.querySelector(".studio");
    const settled = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const stage = () => {
      const panes = [...document.querySelectorAll(".studio-pane:not([hidden])")].map((pane) => pane.getBoundingClientRect());
      return {
        split: studio.dataset.split,
        rail: studio.dataset.rail,
        panes: panes.length,
        narrowest_pane: Math.min(...panes.map((pane) => pane.width)),
        shortest_pane: Math.min(...panes.map((pane) => pane.height)),
      };
    };
    // steady waits until the stage keeps the same arrangement for three
    // frames, or two seconds: the stage arranges its views by its own
    // width, which it learns a frame or more after the rail moves.
    const steady = () => {
      const deadline = performance.now() + 2000;
      let last = "";
      let same = 0;
      const frame = () =>
        settled().then(() => {
          const now = JSON.stringify(stage());
          same = now === last ? same + 1 : 0;
          last = now;
          return same >= 3 || performance.now() > deadline ? stage() : frame();
        });
      return frame();
    };
    // whole waits up to three seconds for the diagram beside the flow to
    // show every element inside its viewer, and says whether it does.
    const whole = () => {
      const deadline = performance.now() + 3000;
      const inside = () => {
        const viewer = document.querySelector(".studio-system-viewer");
        if (viewer === null) {
          return false;
        }
        const box = viewer.getBoundingClientRect();
        const nodes = [...viewer.querySelectorAll("g.node")];
        return (
          nodes.length > 0 &&
          nodes.every((node) => {
            const at = node.getBoundingClientRect();
            return at.left >= box.left - 1 && at.right <= box.right + 1 && at.top >= box.top - 1 && at.bottom <= box.bottom + 1;
          })
        );
      };
      const frame = () => settled().then(() => (inside() || performance.now() > deadline ? inside() : frame()));
      return frame();
    };
    document.querySelector(".studio-split").click();
    return steady()
      .then((after) =>
        whole().then((shown) => ({
          ...after,
          diagram_whole: shown,
          diagram_nodes: document.querySelectorAll(".studio-system-viewer g.node").length,
          overflow_y: document.documentElement.scrollHeight - window.innerHeight,
          scroll_y: window.scrollY,
        }))
      )
      .then((after) => {
      if (after.rail !== "collapsed") {
        return after;
      }
      document.querySelector(".studio-rail-toggle").click();
      return steady().then((reopened) => ({ ...after, with_rail_reopened: reopened }));
    });
  }.toString() +
  ")()";

// changes checks the frame against a design that changes while the frame is
// on screen: it mounts one design, uses the frame, then mounts another over
// it, as the page does with each snapshot the server sends. It reports:
//   - a walk under way when its example gets shorter, then when the flow
//     loses every example;
//   - how many steps the Tab key stops on after the step it was on is
//     deleted, and after a flow without steps gains its steps;
//   - which flow shows, and where the keyboard is, after pressing the count
//     of decisions left when the open decision belongs to the second flow;
//   - what a decision shows for an answer the server holds as a draft, for
//     one an edit to the design replaced, and for one a later confirmed
//     decision replaced;
//   - what failed on the page meanwhile.
async function changes(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const mount = async (subject) => {
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const fresh = async (subject) => {
    await navigate(tab, page);
    await mount(subject);
  };
  const click = async (selector) => {
    await evaluate(tab, "document.querySelector(" + JSON.stringify(selector) + ").click()");
    await settle();
  };
  const ready = () => JSON.parse(fixtureText("6_ready_to_agree"));
  const facts = { errors: [] };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // A walk at its fourth moment; the example then has two moments, then none.
  await fresh(ready());
  for (const control of [".studio-walk-start", ".studio-walk-next", ".studio-walk-next", ".studio-walk-next"]) {
    await click(control);
  }
  const walk =
    "(() => { const position = document.querySelector('.studio-walk-position'); const next = document.querySelector('.studio-walk-next');" +
    " return { position: position ? position.textContent : '', next_disabled: next ? next.disabled : false," +
    " now: [...document.querySelectorAll('li.studio-step[data-walk=\"now\"]')].map((step) => step.dataset.stepKey)," +
    " says_none: document.querySelector('.studio-walk-none') !== null," +
    " walked_steps: document.querySelectorAll('li.studio-step[data-walk]').length }; })()";
  facts.walk_before = await evaluate(tab, walk);
  facts.walk_moments = expectedWalk(ready().studio).moments;
  const shorter = ready();
  shorter.studio.trace_ticks = shorter.studio.trace_ticks.filter((tick) => tick.tick_index < 2);
  await mount(shorter);
  facts.walk_shorter = await evaluate(tab, walk);
  facts.walk_shorter_expected_now = shorter.studio.trace_ticks.find((tick) => tick.tick_index === 1).steps.map((cue) => cue.step_key);
  const without = ready();
  without.studio.trace_ticks = [];
  await mount(without);
  facts.walk_without_example = await evaluate(tab, walk);
  await collect();

  // The keyboard is on the second step; the design then loses that step.
  const tabStops = "document.querySelectorAll('ol.studio-steps > li.studio-step[tabindex=\"0\"]').length";
  await fresh(ready());
  await evaluate(tab, "document.querySelectorAll('li.studio-step')[1].focus()");
  const fewer = ready();
  fewer.studio.flows[0].steps.splice(1, 1);
  await mount(fewer);
  facts.tab_stops_after_delete = await evaluate(tab, tabStops);
  // A flow without steps gains its steps.
  const empty = ready();
  empty.studio.flows[0].steps = [];
  await fresh(empty);
  await mount(ready());
  facts.tab_stops_after_gain = await evaluate(tab, tabStops);
  await collect();

  // Two flows; the open decision belongs to the second, which is not shown.
  const open = JSON.parse(fixtureText("4_open_decisions_skeptic"));
  const second = structuredClone(open.studio.flows[0]);
  second.key = "second_flow";
  second.title = "Second flow";
  open.studio.flows[0].decisions = [];
  open.studio.flows.push(second);
  for (const decision of [...open.studio.decisions, ...second.decisions]) {
    decision.flow_key = "second_flow";
  }
  await fresh(open);
  const shown =
    "(() => { const title = document.querySelector('.studio-flow-title'); const active = document.activeElement;" +
    " const item = document.querySelector('.studio-queue-item:not([hidden]) .studio-decision[data-decision-key][data-open=\"true\"]');" +
    " return { flow: title ? title.textContent : '', on_open_decision: active !== null && item !== null && active.closest('.studio-queue-detail') !== null && active.contains(item) }; })()";
  facts.flow_before_decisions = (await evaluate(tab, shown)).flow;
  await click(".studio-status-link");
  await settle();
  facts.after_decisions = await evaluate(tab, shown);
  await collect();

  // The server holds an answer that is not confirmed yet, then one that
  // another change replaced.
  const answered = (status, extra) => {
    const subject = JSON.parse(fixtureText("4_open_decisions_skeptic"));
    const decision = subject.studio.decisions[0];
    subject.studio.decision_answers = [
      { decision_key: decision.key, answer: decision.options[1].label, seen_revision: "2".repeat(64), status, ...extra },
    ];
    return { subject, answer: decision.options[1].label };
  };
  // decision reads the first decision of the panel under the flow, opened
  // from its row: the answer it says the server holds, the option its form
  // has chosen, whether it offers its form and whether Answer can be pressed
  // as it stands, what it says, how it shows the answer of a settled
  // decision, whether it counts as open, and whether the bar still counts
  // decisions left.
  const decision =
    "(() => { const panel = document.querySelector('.studio-queue-item:not([hidden]) .studio-decision[data-decision-key]'); const text = (selector) => {" +
    " const found = panel.querySelector(selector); return found ? found.textContent : ''; };" +
    " const checked = panel.querySelector('input[type=\"radio\"]:checked'); const button = panel.querySelector('.studio-decision-answer-button');" +
    " return { held: text('.studio-decision-held'), checked: checked ? checked.value : ''," +
    " form: panel.querySelector('.studio-decision-form') !== null, can_answer: button !== null && !button.disabled," +
    " says: panel.textContent, settled_answer: text('.studio-decision-answer span'), open: panel.dataset.open === 'true'," +
    " decisions_left: document.querySelector('.studio-status-link') !== null }; })()";
  const firstDecision = '.studio-queue-row[data-item^="decision:"]';
  const draft = answered("draft", {});
  await fresh(draft.subject);
  await openInPanel(tab, firstDecision);
  facts.draft_answer = { expected: draft.answer, ...(await evaluate(tab, decision)) };
  // An edit to the design replaced the answer.
  const edited = answered("superseded", { superseded_by: "intervening_edit" });
  await fresh(edited.subject);
  await openInPanel(tab, firstDecision);
  facts.answer_replaced_by_edit = { expected: edited.answer, ...(await evaluate(tab, decision)) };
  // A later decision, confirmed, replaced the answer.
  const later = answered("superseded", { superseded_by: "rollback_window" });
  const first = later.subject.studio.decisions[0];
  const window = { ...structuredClone(first), key: "rollback_window", prompt: "How old may a canary be to roll back by itself?" };
  delete window.addresses_finding_id;
  delete window.step_key;
  later.subject.studio.decisions.push(window);
  later.subject.studio.flows[0].decisions.push(structuredClone(window));
  later.subject.studio.decision_answers.push({
    decision_key: "rollback_window", answer: window.options[0].label, seen_revision: "2".repeat(64), status: "confirmed",
  });
  // The server's verdict: the replaced answer is settled by the confirmed
  // decision, and so is the review note it addressed.
  later.subject.studio.agreement = { state: "ready", blockers: [] };
  await fresh(later.subject);
  await openInPanel(tab, firstDecision);
  facts.answer_replaced_by_decision = { expected: later.answer, ...(await evaluate(tab, decision)) };
  await collect();
  return facts;
}

// checkCase checks the fixture of run at one window size, [width, height],
// and returns what the browser drew and did. Each check starts from the
// page freshly loaded with the fixture mounted. timing is how long parsing
// and drawing the fixture took when measureMounts measured it.
async function checkCase(tab, page, input, { name, text }, [width, height], timing) {
  await setViewport(tab, width, height, width < 500);
  await navigate(tab, page);
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  const drawn = await evaluate(tab, DRAWN);
  const marks = await evaluate(tab, MARKS);
  if (input.capture_directory) {
    await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + ".png"));
    // The end of the flow, where its outcome and its decisions sit,
    // for people who review how the marks look.
    const last = "[...document.querySelectorAll('li.studio-step')].at(-1)";
    if (await evaluate(tab, last + " !== undefined")) {
      await evaluate(tab, last + ".focus()");
      await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_end.png"));
      // The checks that follow start from the frame as first drawn.
      await navigate(tab, page);
      await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
    }
    // The flow shown whole, where the canvas offers it.
    if (await evaluate(tab, "document.querySelector('.studio-flow-whole') !== null")) {
      await evaluate(tab, "document.querySelector('.studio-flow-whole').click()");
      await evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
      await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_whole.png"));
      await navigate(tab, page);
      await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
    }
  }
  const flows = JSON.parse(text).studio.flows;
  const observed = {
    fixture: name,
    width,
    height,
    ...timing,
    ...drawn,
    marks: marks.marks,
    cut_marks: marks.cut,
    // The first flow is the one shown.
    expected_steps: flows.length === 0 ? 0 : flows[0].steps.length,
  };
  observed.keyboard = await evaluate(tab, KEYBOARD);
  // Each check starts from the frame as first drawn.
  await navigate(tab, page);
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  observed.expected_answer = expectedAnswer(JSON.parse(text).studio).action;
  observed.expected_answer_item = expectedAnswer(JSON.parse(text).studio).item;
  await openInPanel(tab, FIRST_OPEN_DECISION);
  observed.answer = await evaluate(tab, ANSWER);
  await navigate(tab, page);
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  observed.expected_gesture = expectedGesture(JSON.parse(text).studio);
  observed.gesture = await evaluate(tab, GESTURE);
  if (observed.gesture.offered) {
    // The step now awaits the Architect: its marks, again.
    observed.gesture.cut_marks = (await evaluate(tab, MARKS)).cut;
    if (input.capture_directory) {
      await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_pending.png"));
    }
    Object.assign(observed.gesture, await evaluate(tab, GESTURE_REFUSED));
    // Again from the frame as first drawn: the bar's button while the
    // change awaits the Architect.
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
    await evaluate(tab, GESTURE);
    observed.gesture.press = await evaluate(tab, PRESS_WHILE_PENDING);
  }
  await navigate(tab, page);
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  // The diagram is drawn by the model viewer, which has its own tests:
  // the view around it is checked at one wide and one narrow window.
  if (drawn.lifecycle !== "welcome" && (width === 1440 || width === 375)) {
    observed.expected_system = expectedSystem(JSON.parse(text).studio);
    observed.system = await systemView(
      tab,
      observed.expected_system,
      async () => {
        if (input.capture_directory) {
          await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_sheet.png"));
        }
      },
      // The view as the user first sees it, before the checks reset
      // or zoom it.
      async () => {
        if (input.capture_directory) {
          await new Promise((resolve) => setTimeout(resolve, 250));
          await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_system.png"));
        }
      }
    );
    observed.errors = await evaluate(tab, "window.studioProto.errors.slice()");
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
    // The Design Doc view, at the same two windows.
    observed.expected_doc = expectedDoc(JSON.parse(text).studio);
    observed.doc = await designDoc(tab, observed.expected_doc, async () => {
      if (input.capture_directory) {
        await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_doc.png"));
      }
    });
    observed.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
    // The preview of an option's changes on the diagram.
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
    observed.expected_preview = expectedPreview(JSON.parse(text).studio);
    if (observed.expected_preview.option !== "") {
      observed.preview = await previewOption(tab, observed.expected_preview, drawn.has_split);
      observed.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
    }
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  }
  observed.expected_walk = expectedWalk(JSON.parse(text).studio);
  observed.walk = await evaluate(tab, WALK);
  if (input.capture_directory && observed.walk.offered) {
    // A walk at its third moment, for people who review how it looks.
    const settle = "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))";
    for (const control of [".studio-walk-start", ".studio-walk-next", ".studio-walk-next"]) {
      await evaluate(tab, "document.querySelector(" + JSON.stringify(control) + ").click()");
      await evaluate(tab, settle);
    }
    await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_walk.png"));
  }
  await navigate(tab, page);
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  if (drawn.has_split) {
    // Captured first, with Split on as the user gets it; the check
    // then reopens the rail.
    if (input.capture_directory) {
      await evaluate(tab, 'document.querySelector(".studio-split").click()');
      // As the user sees it once the diagram has settled in its pane:
      // the views take their places, the diagram draws and is shown
      // whole beside the flow (or two seconds pass).
      await evaluate(
        tab,
        "new Promise((resolve) => { const end = performance.now() + 2000; const wait = () => {" +
          " const viewer = document.querySelector('.studio-system-viewer'); const nodes = viewer === null ? [] : [...viewer.querySelectorAll('g.node')];" +
          " const box = viewer === null ? null : viewer.getBoundingClientRect();" +
          " const whole = nodes.length > 0 && nodes.every((node) => { const at = node.getBoundingClientRect();" +
          " return at.left >= box.left - 1 && at.right <= box.right + 1 && at.top >= box.top - 1 && at.bottom <= box.bottom + 1; });" +
          " if (whole || performance.now() > end) { resolve(); } else { requestAnimationFrame(wait); } }; wait(); })"
      );
      await captureScreenshot(tab, path.join(input.capture_directory, name + "_" + width + "_split.png"));
      await navigate(tab, page);
      await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
    }
    observed.after_split = await evaluate(tab, SPLIT);
  }
  return observed;
}

// measureMounts returns how long parsing and drawing took for each case,
// in the order of cases, each on a freshly loaded page. Nothing else runs in
// the browser meanwhile. It first mounts each of runs once without
// measuring: a browser process draws a fixture for the first time several
// times slower than it draws it again (it compiles the code the fixture
// runs, for one), which says nothing of how long the page takes to draw. A
// page that draws slowly is slow in every case.
async function measureMounts(tab, page, runs, cases) {
  await setViewport(tab, VIEWPORTS[0][0], VIEWPORTS[0][1], false);
  for (const { text } of runs) {
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(text) + ")");
  }
  // One window size at a time, as each change of size takes a while.
  const timings = [];
  for (const [width, height] of VIEWPORTS) {
    await setViewport(tab, width, height, width < 500);
    for (const [index, { run, viewport }] of cases.entries()) {
      if (viewport[0] === width) {
        await navigate(tab, page);
        timings[index] = await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(run.text) + ")");
      }
    }
  }
  return timings;
}

// openLane opens a page in a window of its own, for checks to drive while
// other windows are driven, in the color scheme of the run.
async function openLane(dt, colorScheme) {
  const tab = await openWindow(dt);
  // The page follows the system's color scheme: fix it, so that what is
  // drawn and captured does not depend on the machine.
  await dt.send(
    "Emulation.setEmulatedMedia",
    { features: [{ name: "prefers-color-scheme", value: colorScheme || "light" }] },
    tab.sessionId
  );
  return tab;
}

// inParallel runs each of tasks ({ name, run(tab) }) on the first of lanes
// that is free, one task at a time on each lane, and returns their results
// in the order of tasks. Every task sets its window size and loads the page
// before it checks anything, so it does not depend on what ran before it on
// its lane. A task that fails ends the run, naming the task.
async function inParallel(lanes, tasks) {
  const results = new Array(tasks.length);
  let next = 0;
  await Promise.all(
    lanes.map(async (tab) => {
      while (next < tasks.length) {
        const index = next++;
        try {
          results[index] = await tasks[index].run(tab);
        } catch (err) {
          throw new Error(tasks[index].name + ": " + ((err && err.stack) || err));
        }
      }
    })
  );
  return results;
}

async function main() {
  const input = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
  const page = pathToFileURL(await buildPage(input.out_dir)).href;
  const fixtures = fs
    .readdirSync(path.join(pageSource, "src/fixtures"))
    .filter((file) => file.endsWith(".json"))
    .sort();
  // Beside the fixtures as they are, one moment the set does not have: a
  // review note that needs a decision and points to no decision of the
  // design. It awaits the user by itself, with no decision row to show.
  // A fixture is its recorded file joined with its workspace file, under
  // "workspace", or with null when it has none: as fixtures/index.ts joins
  // them.
  const runs = fixtures
    .filter((file) => !file.endsWith(".workspace.json"))
    .map((file) => {
      const name = path.basename(file, ".json");
      const workspace = path.join(pageSource, "src/fixtures", name + ".workspace.json");
      const recorded = JSON.parse(fs.readFileSync(path.join(pageSource, "src/fixtures", file), "utf8"));
      recorded.workspace = fs.existsSync(workspace) ? JSON.parse(fs.readFileSync(workspace, "utf8")) : null;
      return { name, text: JSON.stringify(recorded), viewports: VIEWPORTS };
    });
  const ready = JSON.parse(runs.find((run) => run.name === "6_ready_to_agree").text);
  for (const finding of ready.studio.skeptic_findings) {
    delete finding.addressed_by_decision_key;
  }
  for (const decision of [...ready.studio.decisions, ...ready.studio.flows.flatMap((flow) => flow.decisions)]) {
    delete decision.addresses_finding_id;
  }
  // The server's verdict on that proposal: each note that needs a decision
  // and has none waits for the user.
  ready.studio.agreement = {
    state: "blocked",
    blockers: ready.studio.skeptic_findings
      .filter((finding) => finding.status === "needs_decision" && finding.dismissed_reason === undefined)
      .map((finding) => ({ kind: "review_note", target_key: finding.id, message: "Resolve " + finding.id })),
  };
  runs.push({
    name: "6_review_note_without_decision",
    text: JSON.stringify(ready),
    viewports: VIEWPORTS.filter(([width]) => width === 1440 || width === 375),
  });

  const fixtureText = (name) => runs.find((run) => run.name === name).text;
  const cases = runs.flatMap((run) => run.viewports.map((viewport) => ({ run, viewport })));
  // The checks that are not of one case, by the name the facts give them.
  const sections = {
    changes,
    stage: stageChecks,
    builds: buildChecks,
    card: cardChecks,
    start: startChecks,
    evidence: evidenceChecks,
    drafts: draftChecks,
  };

  const dt = await DevTools.connect(input.devtools);
  try {
    // First, alone in the browser, how long each case takes to draw; then
    // every check, on pages driven at the same time.
    const first = await openLane(dt, input.color_scheme);
    const timings = await measureMounts(first, page, runs, cases);
    const others = await Promise.all(Array.from({ length: LANES - 1 }, () => openLane(dt, input.color_scheme)));
    const done = await inParallel(
      [first, ...others],
      [
        ...Object.entries(sections).map(([name, check]) => ({ name, run: (tab) => check(tab, page, fixtureText) })),
        ...cases.map(({ run, viewport }, index) => ({
          name: run.name + " at " + viewport.join("x"),
          run: (tab) => checkCase(tab, page, input, run, viewport, timings[index]),
        })),
      ]
    );
    const names = Object.keys(sections);
    const facts = { cases: done.slice(names.length), ...Object.fromEntries(names.map((name, index) => [name, done[index]])) };
    process.stdout.write(JSON.stringify(facts));
  } finally {
    dt.close();
  }
}

main().catch((err) => {
  console.error((err && err.stack) || err);
  process.exit(1);
});
