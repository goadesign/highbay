// studio_modules.mjs loads the TypeScript modules of the Studio for the node
// tests (studio_test.mjs, studio_work_test.mjs) as the page bundles them,
// draws their components as HTML, and hands out copies of the lifecycle
// fixtures a test may change.
import path from "node:path";
import vm from "node:vm";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { buildSync } from "esbuild";

// checkpoint is the directory of the views page sources (ui/checkpoint).
const checkpoint = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

// load bundles one TypeScript entry of the page, named relative to
// ui/checkpoint, with everything it imports, and returns its exports.
export function load(entry) {
  return run(entry, { entryPoints: [path.join(checkpoint, entry)] });
}

// render draws the named component of one TypeScript entry of the page with
// the props given, and returns its HTML. The entry is bundled with React's
// server renderer, so that the component and the renderer share one React.
export function render(entry, component, props) {
  if (!drawing.has(entry)) {
    drawing.set(
      entry,
      run(entry, {
        stdin: {
          contents:
            "export * from " +
            JSON.stringify("./" + entry) +
            '; export { createElement } from "react"; export { renderToStaticMarkup } from "react-dom/server";',
          resolveDir: checkpoint,
          sourcefile: entry + ".render.ts",
          loader: "ts",
        },
      })
    );
  }
  const loaded = drawing.get(entry);
  return loaded.renderToStaticMarkup(loaded.createElement(loaded[component], props));
}

// textOf returns the text HTML from render shows, without its tags.
export function textOf(html) {
  return html
    .replace(/<[^>]*>/g, "")
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&amp;/g, "&");
}

// drawing holds, per entry, the bundle render draws its components with.
const drawing = new Map();

// run bundles what entry names with the input given (entry points or a
// source of its own) and returns the bundle's exports.
function run(entry, input) {
  const bundle = buildSync({
    ...input,
    bundle: true,
    write: false,
    platform: "node",
    format: "cjs",
    target: ["node20"],
  });
  const module = { exports: {} };
  const wrapper = vm.runInThisContext(
    "(function (exports, require, module) {" + bundle.outputFiles[0].text + "\n})",
    { filename: entry }
  );
  wrapper(module.exports, createRequire(import.meta.url), module);
  return module.exports;
}

// STUDIO_FIXTURES holds the eight lifecycle fixtures, checked against the
// server's contract.
export const { STUDIO_FIXTURES } = load("src/fixtures/index.ts");

// fixture returns a copy of the named fixture that a test may change.
export function fixture(name) {
  return structuredClone(STUDIO_FIXTURES[name]);
}
