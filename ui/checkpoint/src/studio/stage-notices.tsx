// stage-notices.tsx shows, above the views of the stage, what the user must
// know before reading them: how far the build of the change is, that the
// newest draft does not evaluate and the views show the previous design, and
// what the evaluation reported.

import React from "react";
import type { StudioDesignDiagnosticItem } from "../types";
import { Alert } from "../components/shadcn";
import { type ServiceBuild, serviceBuilds, sliceBadge, testerWords } from "./build-overlays";
import type { Status, StudioSubject } from "./studio-model";
import { plural } from "./words";

// StageNotices shows, above the views, what the user must know before
// reading them. When the newest draft does not evaluate it says that the
// design on screen is the previous one and who repairs the draft, with the
// errors one click away. Otherwise it offers the issues the last evaluation
// reported, if any, as one quiet line.
export function StageNotices({ subject, current }: { subject: StudioSubject; current: Status }) {
  const diagnostics = subject.studio.diagnostics;
  const banner = <BuildBanner subject={subject} />;
  if (current.kind === "errors") {
    return (
      <div className="studio-notices">
        <Alert variant="destructive" className="studio-notice" role="alert">
          <p className="studio-notice-text">
            <strong>You are looking at the previous design.</strong> The newest draft has{" "}
            {plural(current.errors, "error", "errors")}
            {current.architectWorking ? "; the Architect is fixing it." : ". Ask the Architect to fix it."}
          </p>
          <DiagnosticList diagnostics={diagnostics} singular="error" pluralNoun="errors" />
        </Alert>
      </div>
    );
  }
  if (diagnostics.length === 0 && serviceBuilds(subject).length === 0) {
    return null;
  }
  return (
    <div className="studio-notices">
      {banner}
      <DiagnosticList diagnostics={diagnostics} singular="issue" pluralNoun="issues" />
    </div>
  );
}

// BuildBanner says, while a change is built service by service, how many
// services are built and checked, where the Tester's tests stand, and which
// services need attention: a slice returned with findings, or a Builder
// that needs the user. It shows nothing when no such build is under way.
function BuildBanner({ subject }: { subject: StudioSubject }) {
  const slices = serviceBuilds(subject);
  const build = subject.build?.build;
  if (slices.length === 0 || build === undefined || build.state !== "started") {
    return null;
  }
  const checked = slices.filter((slice) => slice.state === "checked").length;
  const tester = testerWords(build.test_writer.tests);
  const attention = slices.filter((slice) => slice.state === "needs_changes" || slice.builder === "needs_you");
  const title = (slice: ServiceBuild) =>
    subject.studio.service_contracts.find((contract) => contract.service_key === slice.serviceKey)?.title ?? slice.serviceKey;
  return (
    <div className="studio-build-banner" role="status">
      <p className="studio-build-summary">
        {checked} of {plural(slices.length, "service", "services")} built and checked
        {tester === undefined ? "" : " · " + tester}
      </p>
      {attention.length > 0 && (
        <ul className="studio-build-attention">
          {attention.map((slice) => {
            const mark = sliceBadge(slice);
            return (
              <li key={slice.serviceKey} data-service-key={slice.serviceKey}>
                <strong>{title(slice)}:</strong> {mark.label}
                {mark.detail === undefined ? "" : " (" + mark.detail + ")"}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}

// DiagnosticList lists what an evaluation reported behind a one-line summary.
function DiagnosticList({
  diagnostics,
  singular,
  pluralNoun,
}: {
  diagnostics: readonly StudioDesignDiagnosticItem[];
  singular: string;
  pluralNoun: string;
}) {
  if (diagnostics.length === 0) {
    return null;
  }
  return (
    <details className="studio-notice-details">
      <summary>{plural(diagnostics.length, singular, pluralNoun)}</summary>
      <ul>
        {diagnostics.map((diagnostic, index) => (
          <li key={index}>{diagnosticText(diagnostic)}</li>
        ))}
      </ul>
    </details>
  );
}

// diagnosticText words one evaluation diagnostic with the place it points to.
function diagnosticText(diagnostic: StudioDesignDiagnosticItem): string {
  const place =
    diagnostic.file === undefined ? "" : diagnostic.file + (diagnostic.line === undefined ? "" : ":" + diagnostic.line) + " — ";
  return place + diagnostic.message;
}
