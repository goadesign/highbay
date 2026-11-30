// studio-frame.tsx renders the Studio: one screen-high workspace for a
// system's design. A 48px bar names the system and what is being looked at,
// offers the views (Flows, System (C4), Design Doc), says what is still
// needed before the user can agree, and carries the single button that moves
// the work forward. Under it the stage shows the chosen view, or two views
// with Split, and a rail beside it shows the team. Below 1080px the Studio
// shows one surface at a time: Map, Chat or Terminals.
//
// The frame owns only what the user chose on this screen (view, Split, rail,
// surface). Everything it says about the work comes from studio-model.ts.

import React, { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { StudioDesignDiagnosticItem, TeamRoleState } from "../types";
import { ROLE_TITLES, describeRoleChip } from "../components/role-labels";
import { Alert, Badge, Button } from "../components/shadcn";
import { stageLayout } from "./stage-layout";
import {
  type PrimaryAction,
  type Readiness,
  type StudioSubject,
  buildProgress,
  lifecycle,
  primaryAction,
  readiness,
  subjectBadge,
  teamSize,
} from "./studio-model";
import { DesignDocOutline, FlowsOutline, SystemOutline } from "./studio-outlines";

// StudioView names one of the three views of the stage.
export type StudioView = "flows" | "system" | "doc";

// StudioSurface names the one surface shown at a time on a small screen.
export type StudioSurface = "map" | "chat" | "terminals";

// VIEW_TITLES names the views in the order of their tabs.
const VIEW_TITLES: ReadonlyArray<readonly [StudioView, string]> = [
  ["flows", "Flows"],
  ["system", "System (C4)"],
  ["doc", "Design Doc"],
];

// SURFACE_TITLES names the small-screen surfaces in the order of their tabs.
const SURFACE_TITLES: ReadonlyArray<readonly [StudioSurface, string]> = [
  ["map", "Map"],
  ["chat", "Chat"],
  ["terminals", "Terminals"],
];

// StudioFrameProps gives the frame the subject to show and the handlers of
// the actions it offers.
export interface StudioFrameProps {
  // subject is what the server returned about the design or Change Card.
  subject: StudioSubject;
  // projectName titles the Studio until the design names its system.
  projectName: string;
  // onPrimaryAction runs when the user presses the bar's single button.
  onPrimaryAction?: (action: PrimaryAction) => void;
  // onOpenWorkstreams runs when the user asks for the list of changes.
  onOpenWorkstreams?: () => void;
  // onStartChange runs when the user submits the first goal of a project.
  onStartChange?: (goal: string) => void;
}

// StudioFrame renders the Studio for one subject.
export function StudioFrame({ subject, projectName, onPrimaryAction, onOpenWorkstreams, onStartChange }: StudioFrameProps) {
  const [view, setView] = useState<StudioView>("flows");
  const [split, setSplit] = useState(false);
  const [railOpen, setRailOpen] = useState(true);
  const [surface, setSurface] = useState<StudioSurface>("map");
  const stageRef = useRef<HTMLElement>(null);
  const viewportWidth = useViewportWidth();
  const stageWidth = useElementWidth(stageRef);
  const arrangement = stageLayout(viewportWidth, stageWidth, split);
  const railId = useId();

  const state = lifecycle(subject);
  const needed = readiness(subject);
  const action = primaryAction(subject);
  const badge = subjectBadge(subject);
  const title = useMemo(() => systemName(subject.studio.model_json) ?? projectName, [subject.studio.model_json, projectName]);
  const single = arrangement.surfaces === "single";

  // showDecisions opens the Flows view on the first decision awaiting the
  // user and moves the keyboard to it.
  const showDecisions = useCallback(() => {
    setView("flows");
    setSurface("map");
    requestAnimationFrame(() => {
      const first = stageRef.current?.querySelector<HTMLElement>('.studio-decision[data-open="true"]');
      if (first) {
        first.tabIndex = -1;
        first.scrollIntoView({ block: "center" });
        first.focus();
      }
    });
  }, []);

  // With Split the stage shows Flows beside (or above) the system; without
  // it, the chosen view alone.
  const panes: StudioView[] = arrangement.split === "off" ? [view] : ["flows", "system"];

  return (
    <div
      className="studio"
      data-lifecycle={state}
      data-surfaces={arrangement.surfaces}
      data-split={arrangement.split}
      data-rail={railOpen ? "open" : "collapsed"}
      data-surface={single ? surface : undefined}
    >
      <header className="studio-bar" aria-label="Studio">
        <div className="studio-bar-identity">
          <h1 className="studio-title" title={title}>
            {title}
          </h1>
          {/* A project with nothing designed has no subject to label yet. */}
          {state !== "welcome" && (
            <Badge
              className="studio-subject"
              variant={badge.tone === "neutral" ? "outline" : badge.tone}
              title={badge.label}
            >
              {badge.label}
            </Badge>
          )}
        </div>
        <Button className="studio-workstreams" variant="ghost" onClick={onOpenWorkstreams}>
          Workstreams
        </Button>
        {state !== "welcome" && (
          <div className="studio-views">
            <ViewTabs view={view} splitOn={arrangement.split !== "off"} onSelect={setView} />
            {!single && (
              <Button
                className="studio-split"
                variant="pill"
                aria-pressed={split}
                onClick={() => setSplit((on) => !on)}
              >
                Split
              </Button>
            )}
          </div>
        )}
        <div className="studio-bar-end">
          <ReadinessText needed={needed} onShowDecisions={showDecisions} />
          <PrimaryButton action={action} onPress={onPrimaryAction} />
          {!single && (
            <Button
              className="studio-team-pill"
              variant="pill"
              aria-expanded={railOpen}
              aria-controls={railId}
              onClick={() => setRailOpen((open) => !open)}
            >
              Team ({teamSize(subject.team)})
            </Button>
          )}
        </div>
      </header>

      <div className="studio-body">
        <main className="studio-stage" ref={stageRef} aria-label="Design" hidden={single && surface !== "map"}>
          <StageNotices subject={subject} />
          {state === "welcome" ? (
            <Welcome onStartChange={onStartChange} />
          ) : (
            <div className="studio-panes">
              {panes.map((pane) => (
                <ViewPane key={pane} view={pane} subject={subject} labelled={arrangement.split !== "off"} />
              ))}
            </div>
          )}
        </main>
        <aside
          id={railId}
          className="studio-rail"
          aria-label="Team"
          hidden={single && surface === "map"}
        >
          {single || railOpen ? (
            <TeamPanel subject={subject} terminalsOnly={single && surface === "terminals"} />
          ) : (
            <TeamStrip roles={subject.team.roles} onOpen={() => setRailOpen(true)} />
          )}
        </aside>
      </div>

      {single && (
        <nav className="studio-surfaces" aria-label="Surfaces">
          {SURFACE_TITLES.map(([name, label]) => (
            <button
              key={name}
              type="button"
              className="studio-surface-tab"
              aria-current={surface === name ? "page" : undefined}
              onClick={() => setSurface(name)}
            >
              {label}
            </button>
          ))}
        </nav>
      )}
    </div>
  );
}

// ViewTabs renders the three view tabs. The arrow keys move between them,
// as in any tab list. With Split on, the stage shows Flows and the system
// together, so no single tab is marked as the one shown.
function ViewTabs({ view, splitOn, onSelect }: { view: StudioView; splitOn: boolean; onSelect: (view: StudioView) => void }) {
  const tabs = useRef<Array<HTMLButtonElement | null>>([]);
  const onKeyDown = (event: React.KeyboardEvent, index: number) => {
    const step = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
    if (step === 0) {
      return;
    }
    event.preventDefault();
    const next = (index + step + VIEW_TITLES.length) % VIEW_TITLES.length;
    onSelect(VIEW_TITLES[next][0]);
    tabs.current[next]?.focus();
  };
  return (
    <div className="studio-tabs" role="tablist" aria-label="Views">
      {VIEW_TITLES.map(([name, label], index) => {
        const selected = !splitOn && view === name;
        return (
          <button
            key={name}
            ref={(element) => {
              tabs.current[index] = element;
            }}
            type="button"
            role="tab"
            id={"studio-tab-" + name}
            className="studio-tab"
            aria-selected={selected}
            aria-controls={"studio-pane-" + name}
            tabIndex={view === name ? 0 : -1}
            onClick={() => onSelect(name)}
            onKeyDown={(event) => onKeyDown(event, index)}
          >
            {label}
          </button>
        );
      })}
    </div>
  );
}

// ReadinessText says the one thing still needed before the user can agree.
// Open decisions are a button that takes the user to the first one.
function ReadinessText({ needed, onShowDecisions }: { needed: Readiness; onShowDecisions: () => void }) {
  if (needed.kind === "none") {
    return null;
  }
  if (needed.kind === "decisions") {
    return (
      <button type="button" className="studio-readiness studio-readiness-link" data-readiness="decisions" onClick={onShowDecisions}>
        {needed.left === 1 ? "1 Decision left" : needed.left + " Decisions left"} <span aria-hidden="true">→</span>
      </button>
    );
  }
  return (
    <span className="studio-readiness" role="status" data-readiness={needed.kind}>
      {readinessLabel(needed)}
    </span>
  );
}

// readinessLabel words a readiness that is not a count of decisions.
function readinessLabel(needed: Exclude<Readiness, { kind: "none" } | { kind: "decisions" }>): string {
  switch (needed.kind) {
    case "stale":
      return needed.errors === 1 ? "Draft has 1 error" : "Draft has " + needed.errors + " errors";
    case "updating":
      return "Updating…";
    case "drafting_services":
      return "Drafting services…";
    case "skeptic_reviewing":
      return "Skeptic reviewing…";
    case "writing_specs":
      return "Writing service specifications (" + needed.done + "/" + needed.total + ")…";
    case "ready":
      return "✓ Ready";
  }
}

// PrimaryButton renders the bar's single button, or nothing when no action
// moves the work forward.
function PrimaryButton({ action, onPress }: { action: PrimaryAction; onPress?: (action: PrimaryAction) => void }) {
  if (action.kind === "none") {
    return null;
  }
  const label =
    action.kind === "agree_and_build"
      ? "Agree & Build"
      : action.kind === "agree_without_review"
      ? "Agree without review"
      : "Approve & Merge";
  const disabled = action.kind === "agree_and_build" && !action.enabled;
  return (
    <Button className="studio-primary" variant="primary" disabled={disabled} onClick={() => onPress?.(action)}>
      {label}
    </Button>
  );
}

// StageNotices shows, above the views, what the user must know before
// reading them: that the draft does not evaluate and the design on screen is
// the previous one, what the last evaluation reported, and how far a build
// is.
function StageNotices({ subject }: { subject: StudioSubject }) {
  const { studio } = subject;
  const progress = buildProgress(subject);
  const failed = studio.refresh_state === "failed";
  const banner = studio.diagnostic_banner;
  if (banner === undefined && studio.diagnostics.length === 0 && progress === undefined) {
    return null;
  }
  return (
    <div className="studio-notices">
      {(banner !== undefined || studio.diagnostics.length > 0) && (
        <Alert variant={failed ? "destructive" : "default"} className="studio-notice" role={failed ? "alert" : "status"}>
          <p className="studio-notice-text">
            {failed && <strong>The design on screen is the last one that evaluated. </strong>}
            {banner ?? "The last evaluation reported " + plural(studio.diagnostics.length, "issue", "issues") + "."}
          </p>
          {studio.diagnostics.length > 0 && (
            <details className="studio-notice-details">
              <summary>{plural(studio.diagnostics.length, "issue", "issues")}</summary>
              <ul>
                {studio.diagnostics.map((diagnostic, index) => (
                  <li key={index}>{diagnosticText(diagnostic)}</li>
                ))}
              </ul>
            </details>
          )}
        </Alert>
      )}
      {progress !== undefined && (
        <p className="studio-build-progress" role="status">
          {progress.checked} of {plural(progress.total, "service", "services")} built and checked
        </p>
      )}
    </div>
  );
}

// diagnosticText words one evaluation diagnostic with the place it points to.
function diagnosticText(diagnostic: StudioDesignDiagnosticItem): string {
  const place =
    diagnostic.file === undefined ? "" : diagnostic.file + (diagnostic.line === undefined ? "" : ":" + diagnostic.line) + " — ";
  return place + diagnostic.message;
}

// ViewPane renders one view of the stage as a tab panel.
function ViewPane({ view, subject, labelled }: { view: StudioView; subject: StudioSubject; labelled: boolean }) {
  const label = VIEW_TITLES.find(([name]) => name === view)?.[1] ?? "";
  return (
    <section
      className="studio-pane"
      role="tabpanel"
      id={"studio-pane-" + view}
      aria-labelledby={"studio-tab-" + view}
      data-view={view}
    >
      {labelled && <h2 className="studio-pane-title">{label}</h2>}
      {view === "flows" && <FlowsOutline studio={subject.studio} />}
      {view === "system" && <SystemOutline studio={subject.studio} />}
      {view === "doc" && <DesignDocOutline studio={subject.studio} />}
    </section>
  );
}

// Welcome is the stage of a project with no design yet: one question and one
// field to answer it.
function Welcome({ onStartChange }: { onStartChange?: (goal: string) => void }) {
  const [goal, setGoal] = useState("");
  const fieldId = useId();
  const trimmed = goal.trim();
  return (
    <form
      className="studio-welcome"
      onSubmit={(event) => {
        event.preventDefault();
        if (trimmed !== "") {
          onStartChange?.(trimmed);
        }
      }}
    >
      <h2 className="studio-welcome-title">What should this system do?</h2>
      <label className="studio-welcome-label" htmlFor={fieldId}>
        Describe the first thing it must do, in your own words. The Architect turns it into flows and services you
        review here.
      </label>
      <textarea
        id={fieldId}
        className="highbay-input studio-welcome-goal"
        rows={5}
        value={goal}
        onChange={(event) => setGoal(event.target.value)}
        placeholder="When a paging alert arrives, open an incident, find the likely cause, and propose a rollback…"
      />
      <Button variant="primary" type="submit" disabled={trimmed === ""}>
        Start designing
      </Button>
    </form>
  );
}

// TeamPanel lists the agents of the team with what each is doing, and under
// them one line that counts what the compiler and the review reported.
// With terminalsOnly it lists only the agents that have a terminal.
function TeamPanel({ subject, terminalsOnly }: { subject: StudioSubject; terminalsOnly: boolean }) {
  const roles = subject.team.roles.filter((role) => !terminalsOnly || role.has_terminal);
  const { studio } = subject;
  const needsDecision = studio.skeptic_findings.filter((finding) => finding.status === "needs_decision").length;
  return (
    <div className="studio-team">
      <h2 className="studio-team-title">{terminalsOnly ? "Terminals" : "Team"}</h2>
      {roles.length === 0 ? (
        <p className="studio-empty">
          {terminalsOnly ? "No agent has a terminal yet. One opens when an agent starts." : "No agent has joined yet."}
        </p>
      ) : (
        <ul className="studio-roles">
          {roles.map((role) => (
            <RoleLine key={role.handle} role={role} />
          ))}
        </ul>
      )}
      {!terminalsOnly && (
        <p className="studio-checks" data-checks="collapsed">
          Checks: {plural(studio.diagnostics.length, "compiler issue", "compiler issues")} ·{" "}
          {plural(studio.skeptic_findings.length, "review note", "review notes")}
          {needsDecision > 0 && " (" + needsDecision + " need a decision)"}
        </p>
      )}
    </div>
  );
}

// RoleLine shows one agent: its role (and the service it builds), its state,
// and what it is doing.
function RoleLine({ role }: { role: TeamRoleState }) {
  const chip = describeRoleChip(role, role.role, []);
  return (
    <li className="studio-role" data-tone={chip.tone}>
      <span className="studio-role-dot" aria-hidden="true" />
      <span className="studio-role-name">{roleName(role)}</span>
      <span className="studio-role-status">{chip.statusLabel}</span>
      {role.activity !== undefined && role.activity !== chip.statusLabel && (
        <span className="studio-role-activity">{role.activity}</span>
      )}
    </li>
  );
}

// TeamStrip is the collapsed rail: one dot per agent, and a button that opens
// the rail.
function TeamStrip({ roles, onOpen }: { roles: readonly TeamRoleState[]; onOpen: () => void }) {
  return (
    <button type="button" className="studio-team-strip" aria-label={"Show the team (" + roles.length + ")"} onClick={onOpen}>
      {roles.map((role) => (
        <span
          key={role.handle}
          className="studio-role-initial"
          data-tone={describeRoleChip(role, role.role, []).tone}
          title={roleName(role)}
        >
          {ROLE_TITLES[role.role].charAt(0)}
        </span>
      ))}
    </button>
  );
}

// roleName names an agent by its role, and by its service when it builds one.
function roleName(role: TeamRoleState): string {
  const title = ROLE_TITLES[role.role];
  return role.service_key === undefined ? title : title + " (" + role.service_key + ")";
}

// plural words a count with its noun.
function plural(n: number, singular: string, pluralNoun: string): string {
  return n + " " + (n === 1 ? singular : pluralNoun);
}

// systemName returns the name the design gives its system, read from the
// model the server generated, or undefined when there is no model yet.
function systemName(modelJson: string): string | undefined {
  if (modelJson === "") {
    return undefined;
  }
  try {
    const model: unknown = JSON.parse(modelJson);
    if (typeof model === "object" && model !== null && "name" in model && typeof model.name === "string" && model.name !== "") {
      return model.name;
    }
  } catch {
    // A model that does not parse has no name to show; the views report it.
  }
  return undefined;
}

// useViewportWidth returns the width of the window, kept current as it is
// resized.
function useViewportWidth(): number {
  const [width, setWidth] = useState(() => window.innerWidth);
  useEffect(() => {
    const update = () => setWidth(window.innerWidth);
    window.addEventListener("resize", update);
    return () => window.removeEventListener("resize", update);
  }, []);
  return width;
}

// useElementWidth returns the width of the element, kept current as it is
// resized. It is 0 until the element is laid out.
function useElementWidth(ref: React.RefObject<HTMLElement | null>): number {
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) {
      return;
    }
    setWidth(element.clientWidth);
    const observer = new ResizeObserver(() => setWidth(element.clientWidth));
    observer.observe(element);
    return () => observer.disconnect();
  }, [ref]);
  return width;
}
