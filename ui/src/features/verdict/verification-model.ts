// Verification views use the report and Story captured for the selected run.
import type { WorkspaceAddress } from "../../domain/journey";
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

const checkTime = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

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

// verificationTime identifies a run by when the server accepted it.
export function verificationTime(acceptedAt: string): string {
  return checkTime.format(new Date(acceptedAt));
}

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
