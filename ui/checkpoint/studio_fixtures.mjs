// studio_fixtures.mjs checks the Studio's fixtures (ui/checkpoint/src/fixtures)
// against the server's contract for build.mjs: each recorded snapshot and
// each workspace file must pass the validators generated into types.ts, so a
// fixture cannot drift from what the server returns.

import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { createRequire } from "node:module";
import * as esbuild from "esbuild";

// verifyStudioFixtures checks every JSON file in fixturesDir against the
// generated closed Zod validators of the TypeScript module at typesTsPath: a
// recorded fixture (<name>.json) part by part, and a workspace file
// (<name>.workspace.json) part by part, each beside its recorded fixture.
// It checks nothing outside the repository, where goModPath does not exist.
export async function verifyStudioFixtures({ goModPath, typesTsPath, fixturesDir }) {
  if (!fs.existsSync(goModPath)) {
    return;
  }
  if (!fs.existsSync(fixturesDir)) {
    return;
  }
  const jsonFiles = fs.readdirSync(fixturesDir).filter((f) => f.endsWith(".json")).sort();
  if (jsonFiles.length === 0) {
    return;
  }
  const typesBundle = await esbuild.build({
    entryPoints: [typesTsPath],
    bundle: true,
    write: false,
    platform: "node",
    format: "cjs",
    target: ["node20"],
  });
  const req = createRequire(import.meta.url);
  const mod = { exports: {} };
  vm.runInNewContext(
    "(function(exports, require, module) { " + typesBundle.outputFiles[0].text + "\n})",
    {
      console,
      process,
      Buffer,
      TextEncoder,
      TextDecoder,
      URL,
      Set,
      Map,
      WeakMap,
      WeakSet,
      Symbol,
      Promise,
      Object,
      Array,
      String,
      Number,
      Boolean,
      RegExp,
      Error,
      TypeError,
      Math,
      Date,
      JSON,
    }
  )(mod.exports, req, mod);

  const {
    isStudioSnapshotResult,
    isChangeCardResult,
    isChangeBuild,
    isTeamSnapshot,
    isChangeList,
    isLiveTargetStatus,
    isVerificationReviewResult,
    isTestFindings,
    isModelConnection,
    isStoryRefreshResult,
    isVerificationListResult,
  } = mod.exports;
  for (const file of jsonFiles) {
    const parsed = JSON.parse(fs.readFileSync(path.join(fixturesDir, file), "utf8"));
    if (file.endsWith(".workspace.json")) {
      if (!jsonFiles.includes(file.replace(/\.workspace\.json$/, ".json"))) {
        throw new Error(`Fixture ${file} has no recorded fixture beside it`);
      }
      const parts = [
        ["changes", isChangeList, false],
        ["live", isLiveTargetStatus, true],
        ["verification", isVerificationReviewResult, true],
        ["findings", isTestFindings, true],
        ["model", isModelConnection, true],
        ["openBuild", isChangeBuild, true],
        ["storyRefresh", isStoryRefreshResult, true],
        ["runs", isVerificationListResult, true],
      ];
      const extra = Object.keys(parsed).filter((key) => !parts.some(([name]) => name === key));
      if (extra.length > 0) {
        throw new Error(`Fixture ${file} has unknown parts: ${extra.join(", ")}`);
      }
      for (const [name, valid, nullable] of parts) {
        if (!(name in parsed) || (parsed[name] === null ? !nullable : !valid(parsed[name]))) {
          throw new Error(`Fixture ${file} failed ${name} validation`);
        }
      }
      continue;
    }
    if (!isStudioSnapshotResult(parsed.studio)) {
      throw new Error(`Fixture ${file} failed isStudioSnapshotResult validation`);
    }
    if (parsed.change !== null && !isChangeCardResult(parsed.change)) {
      throw new Error(`Fixture ${file} failed isChangeCardResult validation`);
    }
    if (parsed.build !== null && !isChangeBuild(parsed.build)) {
      throw new Error(`Fixture ${file} failed isChangeBuild validation`);
    }
    if (!isTeamSnapshot(parsed.team)) {
      throw new Error(`Fixture ${file} failed isTeamSnapshot validation`);
    }
  }
}
