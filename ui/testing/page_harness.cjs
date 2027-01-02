// page_harness.cjs opens the built views page in jsdom against a running
// Highbay test server, for the Go tests that drive the page. The page is
// fetched from the server's GET /views and runs its own script. Its fetch is
// the only bridge to the server: each call becomes a real HTTP request to
// the page's own address carrying the marks a browser adds to a same-origin
// request (Sec-Fetch-Site, and Origin on requests that are not reads). The
// harness records every request so a test can check exactly what the page
// sent.
"use strict";

const path = require("node:path");
const { JSDOM } = require(path.join(__dirname, "../node_modules/jsdom"));

// expect throws message when value is falsy.
function expect(value, message) {
  if (!value) {
    throw new Error(message);
  }
}

// sleep resolves after ms milliseconds.
function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// until polls predicate every 10ms and fails with message after timeoutMs.
async function until(predicate, message, timeoutMs = 10000) {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    let value;
    try {
      value = predicate();
    } catch (err) {
      value = false;
    }
    if (value) {
      return value;
    }
    if (Date.now() > deadline) {
      throw new Error("timed out: " + message);
    }
    await sleep(10);
  }
}

// holdTimeouts pauses a delay only between the test asking to hold it and
// running its callback. A matching delay must identify exactly one callback.
function holdTimeouts(win) {
  const set = win.setTimeout.bind(win);
  const clear = win.clearTimeout.bind(win);
  const delays = new Set();
  const held = new Map();
  let nextID = 0;
  win.setTimeout = (callback, delay, ...args) => {
    if (!delays.has(delay)) {
      return set(callback, delay, ...args);
    }
    const id = --nextID;
    held.set(id, { delay, fire: () => callback(...args) });
    return id;
  };
  win.clearTimeout = (id) => {
    if (!held.delete(id)) {
      clear(id);
    }
  };
  return (delay) => {
    expect(!delays.has(delay), "the test already holds " + delay + " ms timeouts");
    delays.add(delay);
    return async () => {
      const matches = await until(() => {
        const ready = Array.from(held).filter(([, item]) => item.delay === delay);
        return ready.length > 0 ? ready : undefined;
      }, "the page did not schedule a " + delay + " ms timeout");
      expect(matches.length === 1, "expected one held " + delay + " ms timeout, found " + matches.length);
      const [[id, timeout]] = matches;
      held.delete(id);
      delays.delete(delay);
      timeout.fire();
    };
  };
}

// browserFetch sends one page request to origin the way a browser sends a
// same-origin fetch, and records it, with the status and body of its answer
// once the page reads them. A request to any other address fails as
// the page's connect-src 'self' policy would make it fail. Once the page is
// closed, like a closed tab, its requests are stopped and never answer it.
function browserFetch(win, origin, requests, tab, input, init) {
  const url = new URL(String(input), win.location.href);
  if (url.origin !== origin) {
    throw new win.TypeError("Refused to connect to " + url.origin + " (connect-src 'self')");
  }
  const method = String(init.method || "GET").toUpperCase();
  const headers = {};
  for (const [name, value] of Object.entries(init.headers || {})) {
    headers[name] = String(value);
  }
  headers["Sec-Fetch-Site"] = "same-origin";
  headers["Sec-Fetch-Mode"] = "cors";
  headers["Sec-Fetch-Dest"] = "empty";
  if (method !== "GET" && method !== "HEAD") {
    headers["Origin"] = origin;
  }
  let body;
  if (typeof init.body === "string") {
    body = JSON.parse(init.body);
  }
  const record = { method, path: url.pathname, search: url.search, body, headers };
  requests.push(record);
  const controller = new AbortController();
  // A request the page stops is marked aborted: it is never answered.
  const stop = () => {
    record.aborted = true;
    controller.abort();
  };
  if (init.signal) {
    if (init.signal.aborted) {
      stop();
    } else {
      init.signal.addEventListener("abort", stop);
    }
  }
  tab.inFlight.add(controller);
  const settle = (promise) =>
    new Promise((resolve, reject) => {
      promise.then(
        (value) => !tab.closed && resolve(value),
        (err) => !tab.closed && reject(err)
      );
    });
  const answered = fetch(url, { method, headers, body: init.body, signal: controller.signal, redirect: "manual" });
  void answered.then(
    () => {},
    () => tab.inFlight.delete(controller)
  );
  return settle(answered).then((response) => ({
    status: response.status,
    headers: response.headers,
    text: () =>
      settle(response.text())
        .then((text) => {
          record.status = response.status;
          record.answer = text;
          return text;
        })
        .finally(() => {
          tab.inFlight.delete(controller);
        }),
  }));
}

// fetchPage requests origin/views as a browser does when a person opens it.
async function fetchPage(origin) {
  const response = await fetch(origin + "/views", {
    headers: { "Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document" },
  });
  expect(response.status === 200, "GET /views answered " + response.status);
  return { headers: response.headers, html: await response.text() };
}

// parsePage returns the document an HTML parser builds from the page exactly
// as served, without running its script or loading its styles, and the headers
// it came with.
async function parsePage(origin) {
  const { headers, html } = await fetchPage(origin);
  const { DOMParser } = new JSDOM("").window;
  return { headers, doc: new DOMParser().parseFromString(html, "text/html") };
}

// openPage loads origin/views (with #link=<link> when link is given) and runs
// the page. hidden starts the tab hidden; storage copies origin-scoped
// localStorage entries into the new window before bootstrap (modeling reload
// or a sibling tab on the same origin).
//
// jsdom's HTML parser takes most of a second to read the page's script, which
// is several megabytes. openPage gives the parser a one-line script in its
// place. When the parser runs that line, it swaps in an element holding the
// served text, which runs at the same point of the page load.
// TestViewsPagePolicyAllowsOnlyTheServedScript checks that the parser finds
// this same script in the served page.
//
// openPage also empties the page's style element. jsdom applies no rule inside
// a CSS layer, and every rule of the page is in one. When jsdom's CSS parser
// meets syntax it does not know, such as a nested rule, it prints the whole
// stylesheet. The real browser tests check the page's styles.
async function openPage(origin, { link, hidden, storage, historyState, historyEntries, search = "", narrow = false } = {}) {
  const { html } = await fetchPage(origin);
  // The build escapes every closing tag inside the script, so the first
  // opening tag and the only closing tag bound it.
  const open = html.indexOf("<script>");
  const end = html.indexOf("</script>");
  expect(open >= 0 && end > open, "GET /views holds no inline script");
  const start = open + "<script>".length;
  const styleOpen = html.indexOf("<style>");
  const styleEnd = html.indexOf("</style>");
  expect(styleOpen >= 0 && styleEnd > styleOpen && styleEnd < open, "GET /views holds no inline style before its script");
  const head = html.slice(0, styleOpen + "<style>".length) + html.slice(styleEnd, start);
  const requests = [];
  const tab = { closed: false, inFlight: new Set() };
  let isHidden = Boolean(hidden);
  const dom = new JSDOM(head + "runServedScript()" + html.slice(end), {
    url: origin + "/views" + search + (link ? "#link=" + link : ""),
    runScripts: "dangerously",
    pretendToBeVisual: true,
    beforeParse(win) {
      if (storage) {
        for (let i = 0; i < storage.length; i++) {
          const key = storage.key(i);
          if (key !== null) {
            win.localStorage.setItem(key, storage.getItem(key));
          }
        }
      }
      if (Array.isArray(historyEntries) && historyEntries.length > 0) {
        win.history.replaceState(historyEntries[0], "", "/views");
        for (let i = 1; i < historyEntries.length; i++) {
          win.history.pushState(historyEntries[i], "", "/views");
        }
      } else if (historyState !== undefined) {
        win.history.replaceState(historyState, "");
      }
      // jsdom has no layout. Default checks use a desktop media observation;
      // callers exercising narrow-sheet focus behavior pass narrow: true.
      win.matchMedia = (query) => ({ matches: Boolean(narrow) && query.includes("max-width: 900px"), media: query, onchange: null,
        addEventListener() {}, removeEventListener() {} });
      // jsdom has no scroll layout; the native browser owner proves visibility.
      win.HTMLElement.prototype.scrollIntoView = () => {};
      win.HTMLCanvasElement.prototype.getContext = () => null;
      // jsdom measures nothing, so nothing resizes: the Studio keeps the
      // width it read when it mounted (none), and the real browser owns
      // layout evidence.
      win.ResizeObserver = class ResizeObserver {
        observe() {}
        unobserve() {}
        disconnect() {}
      };
      win.TextEncoder = TextEncoder;
      win.TextDecoder = TextDecoder;
      Object.defineProperty(win.document, "hidden", { configurable: true, get: () => isHidden });
      Object.defineProperty(win.document, "visibilityState", {
        configurable: true,
        get: () => (isHidden ? "hidden" : "visible"),
      });
      win.fetch = (input, init = {}) => browserFetch(win, origin, requests, tab, input, init);
      win.runServedScript = () => {
        delete win.runServedScript;
        const script = win.document.createElement("script");
        script.text = html.slice(start, end);
        win.document.currentScript.replaceWith(script);
      };
    },
  });
  const win = dom.window;
  const doc = win.document;
  let hold;
  const page = {
    dom,
    win,
    doc,
    requests,
    // holdTimeout returns the function that runs the timed callback once the
    // test is ready for it. Call before the page schedules that timeout.
    holdTimeout(delay) {
      hold ??= holdTimeouts(win);
      return hold(delay);
    },
    $: (selector) => doc.querySelector(selector),
    $$: (selector) => Array.from(doc.querySelectorAll(selector)),
    text: (selector) => (doc.querySelector(selector) || { textContent: "" }).textContent,
    async projectOption(label) {
      const trigger = await until(() => doc.querySelector('button[aria-label="Project options"]'), "Project options did not appear");
      trigger.focus();
      trigger.dispatchEvent(new win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      const item = await until(() => Array.from(doc.querySelectorAll('[role="menuitem"]'))
        .find((entry) => entry.textContent.trim() === label), "Project options did not offer " + label);
      item.click();
    },
    state: () => doc.getElementById("highbay-workspace-view").dataset.stage,
    status: () => doc.getElementById("highbay-workspace-status").textContent,
    // sent returns the recorded requests to method and path, in order.
    sent: (method, pathname) => requests.filter((r) => r.method === method && r.path === pathname),
    // type replaces a field's text and dispatches the input event a user's
    // typing would. It sets the text through the field's prototype, as the
    // browser does when the user types: React compares the field's text
    // with the one it last saw, and a text set on the element itself would
    // look unchanged to it, so a field that listens only to onChange would
    // never hear of it.
    type(element, value) {
      Object.getOwnPropertyDescriptor(Object.getPrototypeOf(element), "value").set.call(element, value);
      element.dispatchEvent(new win.Event("input", { bubbles: true }));
    },
    // setHidden shows or hides the tab and dispatches visibilitychange.
    setHidden(value) {
      isHidden = value;
      doc.dispatchEvent(new win.Event("visibilitychange"));
    },
    // beforeUnload dispatches a cancelable beforeunload and reports whether
    // the page asked the browser to confirm leaving.
    beforeUnload() {
      const event = new win.Event("beforeunload", { cancelable: true });
      win.dispatchEvent(event);
      return event.defaultPrevented;
    },
    // close ends the page as closing its tab would: open requests stop and
    // the page's script runs no further.
    close() {
      tab.closed = true;
      for (const controller of tab.inFlight) {
        controller.abort();
      }
      win.close();
    },
  };
  return page;
}

// control posts body to the test server's /__test/<name> endpoint.
async function control(origin, name, body) {
  const response = await fetch(origin + "/__test/" + name, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body || {}),
  });
  if (response.status !== 204) {
    throw new Error("test control " + name + " answered " + response.status + ": " + (await response.text()).trim());
  }
}

// api calls the server as a program would, with a bearer credential and no
// browser marks, and returns the status and parsed body.
async function api(origin, method, pathname, body, token) {
  const headers = { Accept: "application/json" };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  if (token) {
    headers.Authorization = "Bearer " + token;
  }
  const response = await fetch(origin + pathname, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await response.text();
  return { status: response.status, body: text === "" ? undefined : JSON.parse(text) };
}

module.exports = { api, control, expect, openPage, parsePage, sleep, until };
