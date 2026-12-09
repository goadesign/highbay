// Verification views use the report and Story captured for the selected run.
import type { WorkspaceAddress } from "../../domain/journey";
import { formatShortDateTime, formatVerificationEnvironment } from "../../domain/roles";
import type { AgreedChangeSummary, VerificationReviewResult, VerificationRun, VerificationScenario } from "../../types";

interface VerifiedScenario {
  scenario: VerificationScenario;
  explanation?: string;
}

interface VerificationFlow {
  key: string;
  title: string;
  address?: WorkspaceAddress;
  changes: AgreedChangeSummary[];
  scenarios: VerifiedScenario[];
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
        key, title: flow?.title ?? "Tests",
        address: flow === undefined ? undefined : {
          kind: "change", id: run.change_id, proposal: {
            revision: run.request_revision, design: { kind: "overview", flowKey: flow.key },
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
