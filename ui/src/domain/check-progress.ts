// Pure presentation of what Highbay observed of a running repository check,
// for its card in Discover and its row in the project's Activity.
import type { RepositoryCheckActivity, RunningRepositoryCheck } from "../types";
import { baselineCheckLabel, dependencyCheckLabel, serviceBoundaryCheckLabel, unsavedResultLabel } from "./adoption";

// RunningCheckReport is what Highbay observed of a running check last, at two
// lengths from one observation: fact leads with what changes, for a one-line
// row, and sentence is the card's and the activity list's full sentence,
// which follows the check's name and never repeats it. fact is absent when
// this server observed nothing of the check, so a one-line row names the
// check instead.
export type RunningCheckReport = { fact?: string; sentence: string };

// runningCheckReport says what Highbay observed of a running check last: its
// step, the packages go test checked so far, that this server cannot follow
// or stop it and that the page updates by itself once it ends, or that
// Highbay keeps trying to save its result and, on a full disk, what frees the
// next try. A check this server cannot follow may already have ended, so its
// sentence claims neither that it runs nor a result; when its helper releases
// the check's folder, the server settles it (settleSavedDependencyCheck) and
// the workspace changes. go test reports no total, so the count never
// implies remaining work; the short count leads with failures, which a narrow
// row must not cut off. A step's sentence says why the step runs when no
// other line of its card does. A failed save says nothing about the check's
// commands, which only its saved result reports. lastHeard dates a step or
// count to the page's last answer from Highbay.
export function runningCheckReport({ progress }: RunningRepositoryCheck, lastHeard = false): RunningCheckReport {
  const heard = lastHeard ? " when last heard" : "";
  const observed = (fact: string) => lastHeard ? `Last heard: ${fact}` : fact;
  switch (progress.type) {
    case "preparing": {
      // The dependency check's card has no other line that says why it
      // runs, so its sentences give the reason; the fact stays short.
      const steps = {
        source: { fact: "Copying the committed module", sentence: "Copying the committed module" },
        modules: { fact: "Downloading Go modules", sentence: "Downloading Go modules" },
        dependency_source: {
          fact: "Preparing the repository",
          sentence: "Preparing the repository to read this commit’s Go module versions",
        },
        dependencies: {
          fact: "Comparing Go module versions",
          sentence: "Comparing this commit’s Go module versions with the versions Highbay needs to read its design",
        },
        repair_design: { fact: "Evaluating the committed design", sentence: "Evaluating the committed design" },
      } satisfies Record<typeof progress.value.step, { fact: string; sentence: string }>;
      const step = steps[progress.value.step];
      return { fact: observed(step.fact), sentence: lastHeard ? `Last heard: ${step.sentence}.` : `${step.sentence}.` };
    }
    case "testing": {
      const { finished, failed } = progress.value;
      if (finished === 0) {
        return {
          fact: observed("No package checked yet"),
          sentence: lastHeard ? "Running tests. No package had been checked when last heard." : "Running tests. No package checked yet.",
        };
      }
      const checked = `${finished} ${finished === 1 ? "package" : "packages"} checked`;
      // A narrow row cuts its end, so the short form leads with failures.
      return failed === 0
        ? { fact: observed(checked), sentence: `Running tests: ${checked}${heard}.` }
        : { fact: observed(`${failed} failed · ${checked}`), sentence: `Running tests: ${checked}, ${failed} failed${heard && `,${heard}`}.` };
    }
    case "unobserved":
      return {
        sentence: "After a restart, Highbay can’t track or stop this check. This page updates automatically when it ends.",
      };
    case "unsaved":
      return progress.value.reason === "no_space" ? {
        fact: "Disk full · result not saved",
        sentence: "The check result isn’t saved: the disk with Highbay’s state folder is full. Free some space so the next try can save it.",
      } : { fact: unsavedResultLabel, sentence: "The check result isn’t saved yet. Trying again." };
  }
}

// slotCheckOperation names the first-use check holding the slot in
// Activity, from the server's reading of that check, and returns what
// Highbay observed of it. A check this server never observed may already
// have ended, so it is named without saying that it runs. The service
// boundary check reports no progress.
export function slotCheckOperation(
  state: RepositoryCheckActivity["state"],
): { operation: string; running?: RunningRepositoryCheck } {
  switch (state.type) {
    case "progress": {
      const { check, observation } = state.value;
      const unobserved = observation.progress.type === "unobserved";
      const operation = check === "baseline" ? unobserved ? "Baseline tests" : baselineCheckLabel("running")
        : unobserved ? "Dependency check" : dependencyCheckLabel("running");
      return { operation, running: observation };
    }
    case "stopping":
      return { operation: state.value.check === "baseline" ? baselineCheckLabel("stopping") : dependencyCheckLabel("stopping") };
    case "dependencies_passed":
      return { operation: dependencyCheckLabel("passed") };
    case "service_imports":
      return { operation: serviceBoundaryCheckLabel };
  }
}

// checkObservation gives a check's row at two lengths: the one-line row leads
// with the short fact of what Highbay observed, and the activity list follows
// the check's name with the card's full sentence. A result Highbay retries to
// save belongs to a check whose helper returned, so the list says only that,
// never that the check still runs.
export function checkObservation(
  operation: string, running: RunningRepositoryCheck | undefined, disconnected: boolean | undefined,
): { summary: string; detail: string } {
  if (running === undefined) return { summary: operation, detail: operation };
  const report = runningCheckReport(running, disconnected);
  const summary = running.progress.type === "unsaved" ? report.sentence : `${operation} · ${report.sentence}`;
  return { summary, detail: report.fact ?? operation };
}
