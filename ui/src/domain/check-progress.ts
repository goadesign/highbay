// Single semantic owner for what Highbay observed of a running repository
// check and the page's contact with Highbay about it, shared by Discover
// cards, Requests and designs rows, saved-request headings, and project Activity.
import type {
  BaselineCheck, DependencyCheck, GoTestPackageResult, RepositoryCheckActivity,
  RepositoryCheckObservation, RunningRepositoryCheck, WorkspaceActivity,
} from "../types";
import type { AdoptionBadgeVariant } from "./adoption";

// CheckContactState is the page's contact with Highbay for a running check.
export type CheckContactState = "recent" | "stale" | "reconnecting";

// RunningCheckReport is what Highbay observed of a running check last, at two
// lengths from one observation: fact leads with what changes, for a one-line
// row, and sentence is the card's and the activity list's full sentence,
// which follows the check's name and never repeats it. lastCompleted carries
// the latest finished Go package from the same testing sample when at least
// one package has finished. fact is absent when this server observed nothing
// of the check, so a one-line row names the check instead.
export type RunningCheckReport = {
  fact?: string;
  sentence: string;
  lastCompleted?: GoTestPackageResult;
};

// unsavedResultLabel names a check whose result Highbay retries to save.
export const unsavedResultLabel = "Result not saved";

// staleCheckWait explains delayed confirmation on check notices and Activity
// without implying that the check stopped or duplicating the badge.
export const staleCheckWait = "Waiting for current results.";

// serviceBoundaryCheckLabel names the running service boundary check.
export const serviceBoundaryCheckLabel = "Checking service boundaries";

// packageResultLabel maps a Go package test outcome to its display text.
// Skipped covers Go's no-test-files output without guessing the reason.
export function packageResultLabel(result: GoTestPackageResult["result"]): string {
  switch (result) {
    case "passed": return "Passed";
    case "failed": return "Failed";
    case "skipped": return "Skipped";
  }
}

// selectRunningCheckObservation picks the whole owner observation matching
// opID from workspace Activity when present, falling back to the adoption
// observation only when no matching owner observation exists. It never
// combines counts from one sample with last_completed from another.
export function selectRunningCheckObservation(
  opID: string | undefined,
  activity: readonly WorkspaceActivity[] | undefined,
  fallback: RunningRepositoryCheck | undefined,
): RepositoryCheckObservation | undefined {
  if (opID === undefined) return undefined;
  if (activity !== undefined) {
    for (const { work } of activity) {
      for (const { actor } of work) {
        if (
          actor.type === "repository_check" &&
          actor.value.state.type === "progress" &&
          actor.value.state.value.observation.op_id === opID
        ) {
          return actor.value.state.value.observation;
        }
      }
    }
  }
  return fallback?.op_id === opID ? fallback : undefined;
}

// dependencyCheckLabel names the design dependency check from its server state.
export function dependencyCheckLabel(state: DependencyCheck["state"] | undefined): string {
  switch (state) {
    case "stopping":
      return "Stopping dependency check";
    case "passed":
      return "Design dependencies passed";
    default:
      return "Checking design dependencies";
  }
}

// baselineCheckLabel names the baseline tests from their server state.
export function baselineCheckLabel(state: BaselineCheck["state"] | undefined): string {
  return state === "stopping" ? "Stopping baseline tests" : "Checking baseline tests";
}

// runningCheckBadge maps a running check and its contact state to the badge
// variant and label shown beside a check's card heading.
export function runningCheckBadge(
  running: RepositoryCheckObservation,
  contact: CheckContactState | undefined,
  liveLabel = "Running",
): { variant: AdoptionBadgeVariant; label: string } {
  if (contact === "reconnecting") return { variant: "warning", label: "Reconnecting" };
  if (contact === "stale") return { variant: "outline", label: "No recent update" };
  if (running.progress.type === "unsaved") return { variant: "warning", label: unsavedResultLabel };
  if (running.progress.type === "unobserved") return { variant: "outline", label: "Started earlier" };
  return { variant: "accent", label: liveLabel };
}

// runningCheckWaitLabel names what a saved request awaits in a Requests and designs row
// or saved-request heading when the check's server state is unobserved or
// unsaved, without claiming current activity. Returns undefined otherwise.
export function runningCheckWaitLabel(
  kind: "baseline" | "dependencies" | "repair" | "dependency_update",
  running: RepositoryCheckObservation | undefined,
): string | undefined {
  if (running?.progress.type === "unsaved") {
    switch (kind) {
      case "baseline": return "Baseline test result not saved";
      case "dependencies": return "Dependency check result not saved";
      case "repair": return "Test fix result not saved";
      case "dependency_update": return "Dependency update result not saved";
    }
  }
  if (running?.progress.type === "unobserved") {
    if (kind === "baseline") return "Baseline tests started earlier";
    if (kind === "dependencies") return "Dependency check started earlier";
  }
  return undefined;
}

// runningCheckReport says what Highbay observed of a running check last: its
// step, the packages go test checked so far (with the latest finished package
// from the same sample when at least one completed), that this server cannot
// follow or stop it and that the page updates by itself once it ends, or that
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
export function runningCheckReport(
  { progress, last_completed }: RepositoryCheckObservation,
  lastHeard = false,
): RunningCheckReport {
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
          fact: observed("Running tests"),
          sentence: lastHeard ? "Running tests when last heard." : "Running tests.",
        };
      }
      const checked = `${finished} ${finished === 1 ? "package" : "packages"} checked`;
      // A narrow row cuts its end, so the short form leads with failures.
      // Once results exist, omit the repeated "Running tests:" prefix because
      // the card heading, badge, and Activity label already name the check.
      return failed === 0
        ? { fact: observed(checked), sentence: `${checked}${heard}.`, lastCompleted: last_completed }
        : {
          fact: observed(`${failed} failed · ${checked}`),
          sentence: `${checked}, ${failed} failed${heard && `,${heard}`}.`,
          lastCompleted: last_completed,
        };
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
): { operation: string; running?: RepositoryCheckObservation } {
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

// observedCheckOperationIDs derives the running check operation IDs from the
// typed activity actors so Activity subscribes only to primitive contact state
// transitions for the checks it displays.
export function observedCheckOperationIDs(
  observed: readonly WorkspaceActivity[],
  repairOpID: string | undefined,
): { repositoryCheckOpID?: string; repairCheckOpID?: string } {
  let repositoryCheckOpID: string | undefined;
  let repairCheckOpID: string | undefined;
  for (const { work } of observed) {
    for (const { actor } of work) {
      if (actor.type === "repository_check" && actor.value.state.type === "progress") {
        repositoryCheckOpID = actor.value.state.value.observation.op_id;
      } else if (actor.type === "highbay" && actor.value === "repair_check") {
        repairCheckOpID = repairOpID;
      }
    }
  }
  return { repositoryCheckOpID, repairCheckOpID };
}

// checkObservation gives a check's row at two lengths plus its tone: the
// one-line row leads with the short fact (or "No recent update" when an answer
// is late), and the list follows the check's name with the card's sentence
// and latest finished package when present. Only live server-observed work
// uses "working"; stale, unobserved, and unsaved checks stay "unconfirmed".
export function checkObservation(
  operation: string,
  running: RepositoryCheckObservation | undefined,
  contact?: CheckContactState,
): { summary: string; detail: string; tone: "working" | "unconfirmed" } {
  if (running === undefined) return { summary: operation, detail: operation, tone: "working" };
  const report = runningCheckReport(running, contact === "reconnecting");
  const lastPackage = report.lastCompleted === undefined ? undefined
    : `Last finished: ${report.lastCompleted.package} (${packageResultLabel(report.lastCompleted.result)}).`;
  const sentence = [report.sentence, lastPackage].filter(Boolean).join(" ");
  const summary = running.progress.type === "unsaved" ? sentence : `${operation} · ${sentence}`;
  const detail = report.fact ?? operation;
  if (contact === "stale") {
    return { summary: `${summary} ${staleCheckWait}`, detail: "No recent update", tone: "unconfirmed" };
  }
  const unconfirmed = contact === "reconnecting" ||
    running.progress.type === "unobserved" || running.progress.type === "unsaved";
  return { summary, detail, tone: unconfirmed ? "unconfirmed" : "working" };
}
