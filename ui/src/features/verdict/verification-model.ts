// Verification views use the report and Story captured for the selected run.
import type { WorkspaceAddress } from "../../domain/journey";
import { formatShortDateTime, formatVerificationEnvironment, verificationScenarioOutcomeLabel } from "../../domain/roles";
import { requiredTestsMissingLabel, verificationPassed } from "../../domain/verification";
import type {
  AgreedChangeSummary, BuildVerificationList, ProgressStep, VerificationReviewResult, VerificationRun,
  VerificationRunning, VerificationScenario,
} from "../../types";

export interface AgreedFlowVerification {
  key: string;
  flowKey: string;
  story: string;
  title: string;
  changed: boolean;
  address: WorkspaceAddress;
  status: VerificationSummary["status"] | "uncovered" | "unmapped" | "not_reported" | "running" | "not_completed";
  summary: string;
  explanation?: string;
}

interface VerifiedScenario {
  scenario: VerificationScenario;
  explanation?: string;
}

interface VerificationFlow {
  key: string;
  flowKey?: string;
  story?: string;
  title: string;
  address?: WorkspaceAddress;
  changes: AgreedChangeSummary[];
  scenarios: VerifiedScenario[];
}

interface VerificationSummary {
  status: "passed" | "failed" | "incomplete";
  summary: string;
}

interface AdditionalVerificationSummary extends VerificationSummary {
  kind: "unchanged" | "unmapped";
  title: string;
}

// verificationHeading describes the recorded result, including a run that could not finish.
// A failed report leads, because Builders repair it before the Tester adds missing tests.
export function verificationHeading(run: VerificationRun): string {
  if (run.state.type === "running") return "Verification is running";
  if (run.state.type === "not_completed") return "Verification did not finish";
  const { report, missing_required_tests: missing } = run.state.value;
  const missingLabel = requiredTestsMissingLabel(missing.length);
  if (report.passed) {
    if (missing.length > 0) return missingLabel;
    return report.counts.required === 0 ? "Existing checks passed" : `${scenarioCountLabel(report.counts.passed)} passed`;
  }
  const failures = report.counts.failed;
  const failed = failures > 0 ? `${scenarioCountLabel(failures)} failed` : "Verification did not pass";
  return missing.length > 0 ? `${failed} · ${missingLabel}` : failed;
}

// The verifier's checkout and declaration are part of preparing the build and tests.
const verificationStepByStage: Record<VerificationRunning["progress"]["value"]["stage"], 0 | 1 | 2 | 3> = {
  checkout: 0,
  build: 0,
  compile: 1,
  describe: 1,
  startup: 2,
  suite: 2,
  report: 3,
};

// verificationChecklist shows the recorded stage and the declared scenario total when known.
export function verificationChecklist(progress: VerificationRunning["progress"]): {
  steps: ProgressStep[];
  currentLabel: string;
} {
  const { stage } = progress.value;
  const current = verificationStepByStage[stage];
  const total = progress.type === "running_scenarios" ? progress.value.scenario_total : undefined;
  const scenarios = total === undefined ? "Run the scenarios" : total === 0 ? "Run the test suite" :
    `Run ${scenarioCountLabel(total)}`;
  const titles: readonly [string, string, string, string] = [
    "Build the services", "Compile the tests", stage === "startup" ? "Start the services" : scenarios,
    total === 0 ? "Check what the tests prove" : "Check what the scenarios prove",
  ];
  const detail = stage === "checkout" ? "Fetch the build files" : stage === "describe" ? "Read the scenario list" : undefined;
  return {
    steps: titles.map((title, index) => ({
      title, status: index < current ? "done" : index === current ? "in_progress" : "pending",
      detail: index === current ? detail : undefined,
    })),
    currentLabel: detail ?? titles[current],
  };
}

// earlierRunBannerText explains how an earlier verification run relates to the
// current build's latest run without claiming Approve and merge unless the
// current run actually passed on current inputs.
export function earlierRunBannerText(
  result: Pick<VerificationReviewResult, "candidate_commit">,
  currentRun: VerificationRun | undefined,
): string {
  if (currentRun === undefined) {
    return "Earlier verification run — open the current result to see the latest build check.";
  }
  const sameCommit = currentRun.candidate_commit === result.candidate_commit;
  if (verificationPassed(currentRun)) {
    if (currentRun.inputs_current) {
      return sameCommit
        ? "Earlier verification run — Approve and merge on Validate uses the latest passed run."
        : "Earlier run from an outdated commit — Approve and merge on Validate applies only to the current passed build.";
    }
    return sameCommit
      ? "Earlier verification run — the build has newer changes since its latest check."
      : "Earlier run from an outdated commit — the build has newer changes since its latest check.";
  }
  if (currentRun.state.type === "running") {
    return sameCommit
      ? "Earlier verification run — a newer check is running on this build."
      : "Earlier run from an outdated commit — a newer check is running on the current build.";
  }
  if (currentRun.state.type === "not_completed") {
    return sameCommit
      ? "Earlier verification run — the current check on this build did not finish."
      : "Earlier run from an outdated commit — the current check on the current build did not finish.";
  }
  const missing = currentRun.state.value.missing_required_tests.length;
  if (currentRun.state.value.report.passed && missing > 0) {
    const tests = missing === 1 ? "a required test" : `${missing} required tests`;
    return sameCommit
      ? `Earlier verification run — the current check is missing ${tests}.`
      : `Earlier run from an outdated commit — the current build is missing ${tests}.`;
  }
  return sameCommit
    ? "Earlier verification run — the current check on this build did not pass."
    : "Earlier run from an outdated commit — the current check on the current build did not pass.";
}

// verificationTime identifies a run by when the server accepted it.
export function verificationTime(acceptedAt: string): string {
  return formatShortDateTime(acceptedAt);
}

export { formatVerificationEnvironment };

// scenarioOutcome labels the result of a scenario independently of its flow.
export function scenarioOutcome(scenario: VerificationScenario): string {
  return verificationScenarioOutcomeLabel(scenario.outcome);
}

// agreementAddress reads exactly the design named in the recorded agreement.
export function agreementAddress(agreement: AgreedChangeSummary): WorkspaceAddress {
  return { kind: "change", id: agreement.change_id, proposal: { revision: agreement.request_revision, saved: true } };
}

// verificationFlows groups only scenarios the report returned. Unmapped tests
// stay together, including anonymous cases that have no public flow association.
export function verificationFlows(run: VerificationReviewResult): VerificationFlow[] {
  if (run.state.type !== "completed") return [];
  const { story_context: story } = run.review;
  const tests = story.state === "recorded" && story.mapping.state === "mapped" ? story.mapping.required_tests : [];
  const coverage = story.state === "recorded" && story.test_coverage.state === "recorded"
    ? story.test_coverage.coverage_statements : [];
  const recordedFlows = story.state === "recorded" ? story.stories : [];
  const testsByScenario = new Map(tests.map((test) => [test.scenario, test]));
  const explanations = new Map(coverage.map((item) => [item.scenario, item.explanation]));
  const byFlow = new Map<string, Omit<VerificationFlow, "changes"> & { touching: Set<string> }>();
  for (const scenario of run.state.value.report.scenarios) {
    const test = testsByScenario.get(scenario.id);
    const flow = test === undefined ? undefined : recordedFlows.find(({ name }) => name === test.story)
      ?.flows.find(({ key }) => key === test.flow_key);
    const key = flow === undefined ? "" : JSON.stringify([test?.story, flow.key]);
    let group = byFlow.get(key);
    if (group === undefined) {
      group = {
        key, flowKey: flow?.key, story: flow === undefined ? undefined : test?.story, title: flow?.title ?? "Scenarios",
        address: flow === undefined ? undefined : {
          kind: "change", id: run.change_id, proposal: {
            revision: run.request_revision, saved: true, design: { kind: "overview", flowKey: flow.key },
          },
        },
        touching: new Set(),
        scenarios: [],
      };
      byFlow.set(key, group);
    }
    if (flow !== undefined && test !== undefined) {
      for (const agreement of test.touching_agreements) {
        group.touching.add(JSON.stringify([agreement.change_id, agreement.request_revision]));
      }
    }
    group.scenarios.push({ scenario, explanation: explanations.get(scenario.id) });
  }
  return Array.from(byFlow.values(), ({ touching, ...group }) => ({
    ...group,
    changes: run.agreements.filter((agreement) => touching.has(JSON.stringify([agreement.change_id, agreement.request_revision]))),
  }));
}

// verificationAgreedFlows shows changed flows and any unchanged flow whose
// required scenario the report omitted, against the recorded Story.
export function verificationAgreedFlows(run: VerificationReviewResult): AgreedFlowVerification[] {
  const { story_context: story } = run.review;
  if (story.state !== "recorded") return [];
  const changedKeys = new Set(story.changed_flow_keys);
  const missing = new Set(run.state.type === "completed"
    ? run.state.value.missing_required_tests.map((test) => JSON.stringify([test.story, test.flow_key]))
    : undefined);
  const mappingRecorded = story.mapping.state === "mapped";
  const tests = story.mapping.state === "mapped" ? story.mapping.required_tests : [];
  const coverage = story.test_coverage.state === "recorded" ? story.test_coverage.coverage_statements : [];
  const explanations = new Map(coverage.map((item) => [item.scenario, item.explanation]));
  const scenariosByID = new Map(
    run.state.type === "completed"
      ? run.state.value.report.scenarios.map((scenario) => [scenario.id, scenario])
      : [],
  );
  const seen = new Set<string>();
  const rows: AgreedFlowVerification[] = [];
  for (const recordedStory of story.stories) {
    for (const flow of recordedStory.flows) {
      const dedupeKey = JSON.stringify([recordedStory.name, flow.key]);
      const changed = changedKeys.has(flow.key);
      const missingTest = missing.has(dedupeKey);
      if (!changed && !missingTest) continue;
      if (seen.has(dedupeKey)) continue;
      seen.add(dedupeKey);
      const address: WorkspaceAddress = {
        kind: "change",
        id: run.change_id,
        proposal: {
          revision: run.request_revision,
          saved: true,
          design: { kind: "overview", flowKey: flow.key },
        },
      };
      const row = { key: dedupeKey, flowKey: flow.key, story: recordedStory.name, title: flow.title, changed, address };
      if (missingTest) {
        rows.push({ ...row, status: "failed", summary: "No test ran" });
        continue;
      }
      if (run.state.type === "running") {
        rows.push({
          ...row,
          status: "running",
          summary: "Waiting for verification",
        });
        continue;
      }
      if (run.state.type === "not_completed") {
        rows.push({
          ...row,
          status: "not_completed",
          summary: "Did not finish",
        });
        continue;
      }
      if (!mappingRecorded) {
        rows.push({
          ...row,
          status: "unmapped",
          summary: "Flow mapping not recorded",
        });
        continue;
      }
      const mapped = tests.filter((item) => item.story === recordedStory.name && item.flow_key === flow.key);
      if (mapped.length === 0) {
        rows.push({
          ...row,
          status: "uncovered",
          summary: "Not covered by a scenario",
        });
        continue;
      }
      const scenarios = mapped.flatMap((item) => {
        const scenario = scenariosByID.get(item.scenario);
        return scenario === undefined ? [] : [scenario];
      });
      if (scenarios.length === 0) {
        rows.push({
          ...row,
          status: "not_reported",
          summary: "Not reported in this run",
        });
        continue;
      }
      const summary = summarizeScenarioOutcomes(scenarios);
      const problem = scenarios.find(({ outcome }) => outcome === "failed") ??
        scenarios.find(({ outcome }) => outcome !== "passed");
      const explanation = problem === undefined
        ? scenarios.map((scenario) => explanations.get(scenario.id)).find((text) => text !== undefined)
        : problem.error ?? problem.checks?.find((check) => !check.passed)?.diagnostic;
      rows.push({
        ...row,
        ...summary,
        explanation,
      });
    }
  }
  return rows;
}

// verificationEarlierFailures returns earlier completed failed verification
// attempts on the same build target that were repaired before the current passing run.
export function verificationEarlierFailures(
  run: VerificationReviewResult,
  history: BuildVerificationList,
): VerificationRun[] {
  if (!verificationPassed(run)) return [];
  const currentTime = Date.parse(run.accepted_at);
  return history.runs.filter((entry) => {
    if (entry.run_id === run.run_id || entry.target_id !== run.target_id) return false;
    const entryTime = Date.parse(entry.accepted_at);
    if (Number.isFinite(currentTime) && Number.isFinite(entryTime) && entryTime > currentTime) return false;
    return entry.state.type === "completed" && !verificationPassed(entry);
  });
}

// verificationAdditionalScenarios summarizes the report rows outside the agreed
// changed flows, keeping unmapped scenarios separate from mapped existing flows.
export function verificationAdditionalScenarios(
  changedFlowKeys: readonly string[],
  groups: readonly VerificationFlow[],
): AdditionalVerificationSummary[] {
  const changedKeys = new Set(changedFlowKeys);
  const unchanged = groups.filter(({ flowKey }) => flowKey !== undefined && !changedKeys.has(flowKey));
  const unmapped = groups.find(({ flowKey }) => flowKey === undefined);
  const summaries: AdditionalVerificationSummary[] = [];
  if (unchanged.length > 0) {
    const title = unchanged.length === 1 ? unchanged[0].title : "Existing flows";
    const scenarios = unchanged.flatMap((group) => group.scenarios.map(({ scenario }) => scenario));
    summaries.push({ kind: "unchanged", title, ...summarizeScenarioOutcomes(scenarios) });
  }
  if (unmapped !== undefined) {
    const scenarios = unmapped.scenarios.map(({ scenario }) => scenario);
    summaries.push({ kind: "unmapped", title: "Other scenarios", ...summarizeScenarioOutcomes(scenarios) });
  }
  return summaries;
}

// summarizeScenarioOutcomes preserves the recorded outcome for every reported case.
function summarizeScenarioOutcomes(scenarios: readonly VerificationScenario[]): VerificationSummary {
  const counts: Record<VerificationScenario["outcome"], number> = { passed: 0, failed: 0, not_run: 0, harness_error: 0 };
  for (const scenario of scenarios) counts[scenario.outcome]++;
  const status = counts.failed > 0 ? "failed" : counts.passed === scenarios.length ? "passed" : "incomplete";
  const outcomes: readonly [number, string][] = [
    [counts.passed, "passed"],
    [counts.failed, "failed"],
    [counts.not_run, "did not run"],
    [counts.harness_error, "could not run"],
  ];
  const summary = outcomes.flatMap(([count, label]) => count === 0 ? [] : [`${scenarioCountLabel(count)} ${label}`]).join(" · ");
  return { status, summary };
}

// scenarioCountLabel uses the same report unit while the check runs and after it settles.
function scenarioCountLabel(count: number): string {
  return `${count} ${count === 1 ? "scenario" : "scenarios"}`;
}
