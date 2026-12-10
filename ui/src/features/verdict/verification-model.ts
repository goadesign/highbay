// Verification views use the report and Story captured for the selected run.
import type { WorkspaceAddress } from "../../domain/journey";
import { formatShortDateTime, formatVerificationEnvironment } from "../../domain/roles";
import type {
  AgreedChangeSummary, BuildVerificationList, VerificationReviewResult, VerificationRun, VerificationScenario,
} from "../../types";

export interface AgreedFlowVerification {
  key: string;
  story: string;
  title: string;
  address: WorkspaceAddress;
  status: "passed" | "failed" | "uncovered" | "unmapped" | "not_reported" | "running" | "not_completed";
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

interface AdditionalVerificationSummary {
  kind: "unchanged" | "unmapped";
  title: string;
  status: "passed" | "failed" | "incomplete";
  summary: string;
}

const outcomeTitles: Record<VerificationScenario["outcome"], string> = {
  passed: "Passed",
  failed: "Failed",
  not_run: "Did not run",
  harness_error: "Could not run",
};

// verificationHeading describes the recorded result, including a run that could not finish.
export function verificationHeading(run: VerificationRun): string {
  if (run.state.type === "running") return "Verification is running";
  if (run.state.type === "not_completed") return "Verification did not finish";
  const { report } = run.state.value;
  if (report.passed && report.counts.required === 0) return "Existing checks passed";
  if (report.passed) return `${report.counts.passed} ${report.counts.passed === 1 ? "test" : "tests"} passed`;
  const failures = report.counts.failed;
  return failures > 0 ? `${failures} ${failures === 1 ? "test" : "tests"} failed` : "Verification did not pass";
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
  if (currentRun.state.type === "completed" && currentRun.state.value.report.passed) {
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
  return outcomeTitles[scenario.outcome];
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
        key, flowKey: flow?.key, story: flow === undefined ? undefined : test?.story, title: flow?.title ?? "Tests",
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

// verificationAgreedFlows pairs every changed agreed flow from the recorded
// Story context with its observed test outcome. It reports "Not covered by a
// test" only when Highbay recorded the flow-to-test mapping and no test was
// mapped to that flow.
export function verificationAgreedFlows(run: VerificationReviewResult): AgreedFlowVerification[] {
  const { story_context: story } = run.review;
  if (story.state !== "recorded" || story.changed_flow_keys.length === 0) return [];
  const changedKeys = new Set(story.changed_flow_keys);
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
      if (!changedKeys.has(flow.key)) continue;
      const dedupeKey = JSON.stringify([recordedStory.name, flow.key]);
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
      if (run.state.type === "running") {
        rows.push({
          key: dedupeKey,
          story: recordedStory.name,
          title: flow.title,
          address,
          status: "running",
          summary: "Waiting for verification",
        });
        continue;
      }
      if (run.state.type === "not_completed") {
        rows.push({
          key: dedupeKey,
          story: recordedStory.name,
          title: flow.title,
          address,
          status: "not_completed",
          summary: "Did not finish",
        });
        continue;
      }
      if (!mappingRecorded) {
        rows.push({
          key: dedupeKey,
          story: recordedStory.name,
          title: flow.title,
          address,
          status: "unmapped",
          summary: "Flow mapping not recorded",
        });
        continue;
      }
      const mapped = tests.filter((item) => item.story === recordedStory.name && item.flow_key === flow.key);
      if (mapped.length === 0) {
        rows.push({
          key: dedupeKey,
          story: recordedStory.name,
          title: flow.title,
          address,
          status: "uncovered",
          summary: "Not covered by a test",
        });
        continue;
      }
      const scenarios = mapped.flatMap((item) => {
        const scenario = scenariosByID.get(item.scenario);
        return scenario === undefined ? [] : [scenario];
      });
      if (scenarios.length === 0) {
        rows.push({
          key: dedupeKey,
          story: recordedStory.name,
          title: flow.title,
          address,
          status: "not_reported",
          summary: "Not reported in this run",
        });
        continue;
      }
      const failed = scenarios.filter((scenario) => scenario.outcome !== "passed");
      if (failed.length > 0) {
        const first = failed[0];
        const firstDiag = first.error ?? first.checks?.find((check) => !check.passed)?.diagnostic;
        rows.push({
          key: dedupeKey,
          story: recordedStory.name,
          title: flow.title,
          address,
          status: "failed",
          summary: scenarios.length === 1
            ? "1 test failed"
            : `${failed.length} of ${scenarios.length} tests failed`,
          explanation: firstDiag,
        });
        continue;
      }
      const firstExplanation = scenarios.map((scenario) => explanations.get(scenario.id)).find((text) => text !== undefined);
      rows.push({
        key: dedupeKey,
        story: recordedStory.name,
        title: flow.title,
        address,
        status: "passed",
        summary: `${scenarios.length} ${scenarios.length === 1 ? "test" : "tests"} passed`,
        explanation: firstExplanation,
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
  if (run.state.type !== "completed" || !run.state.value.report.passed) return [];
  const currentTime = Date.parse(run.accepted_at);
  return history.runs.filter((entry) => {
    if (entry.run_id === run.run_id || entry.target_id !== run.target_id) return false;
    const entryTime = Date.parse(entry.accepted_at);
    if (Number.isFinite(currentTime) && Number.isFinite(entryTime) && entryTime > currentTime) return false;
    return entry.state.type === "completed" && !entry.state.value.report.passed;
  });
}

// verificationAdditionalTests summarizes the report rows outside the agreed
// changed flows, keeping unmapped tests separate from mapped existing flows.
export function verificationAdditionalTests(
  changedFlowKeys: readonly string[],
  groups: readonly VerificationFlow[],
): AdditionalVerificationSummary[] {
  const changedKeys = new Set(changedFlowKeys);
  const unchanged = groups.filter(({ flowKey }) => flowKey !== undefined && !changedKeys.has(flowKey));
  const unmapped = groups.find(({ flowKey }) => flowKey === undefined);
  const summaries: AdditionalVerificationSummary[] = [];
  if (unchanged.length > 0) {
    const title = unchanged.length === 1 ? unchanged[0].title : "Existing flows";
    summaries.push(summarizeAdditionalTests("unchanged", title, unchanged.flatMap(({ scenarios }) => scenarios)));
  }
  if (unmapped !== undefined) summaries.push(summarizeAdditionalTests("unmapped", "Other tests", unmapped.scenarios));
  return summaries;
}

// summarizeAdditionalTests preserves the recorded outcome for every reported case.
function summarizeAdditionalTests(
  kind: AdditionalVerificationSummary["kind"], title: string, scenarios: VerifiedScenario[],
): AdditionalVerificationSummary {
  const counts: Record<VerificationScenario["outcome"], number> = { passed: 0, failed: 0, not_run: 0, harness_error: 0 };
  for (const { scenario } of scenarios) counts[scenario.outcome]++;
  const status = counts.failed > 0 ? "failed" : counts.passed === scenarios.length ? "passed" : "incomplete";
  const summary = [
    [counts.passed, "passed"],
    [counts.failed, "failed"],
    [counts.not_run, "did not run"],
    [counts.harness_error, "could not run"],
  ].flatMap(([count, label]) => count === 0 ? [] : [`${count} ${count === 1 ? "test" : "tests"} ${label}`]).join(" · ");
  return { kind, title, status, summary };
}
