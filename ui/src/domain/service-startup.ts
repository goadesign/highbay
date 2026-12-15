// Startup review and retry are two ways a Build can need the project owner.
import type {
  BuildTargetProgress, LocalDependencyLaunch, ServiceLaunch, ServiceStartupReview,
  ServiceStartupStatus, StartupValue, VerificationAttempt,
} from "../types";

export type StartupReview = Extract<ServiceStartupStatus["progress"], { state: "first_review" | "update_review" }>;
type StartupFailure = NonNullable<VerificationAttempt["startup_failure"]>;

export type StartupAttention =
  | { kind: "review"; review: StartupReview }
  | { kind: "blocked"; failure: StartupFailure; canRetry: boolean };

// startupAttention is the Verify state used by the Build row, the Needs you
// tray and the retry control. A stopped attempt may be read while paused.
export function startupAttention(
  phase: BuildTargetProgress["phase"], paused: boolean,
  startup?: ServiceStartupStatus, latest?: VerificationAttempt,
): StartupAttention | undefined {
  const progress = startup?.progress;
  if (!paused && (progress?.state === "first_review" || progress?.state === "update_review")) {
    return { kind: "review", review: progress };
  }
  if (phase === "verification_blocked" && latest?.inputs_current === true && latest.startup_failure !== undefined) {
    return { kind: "blocked", failure: latest.startup_failure, canRetry: !paused };
  }
}

export type StartupResource = (
  | { kind: "service"; command: string; launch: ServiceLaunch }
  | { kind: "dependency"; launch: LocalDependencyLaunch }
) & {
  id: string;
  key: string;
  developmentSources: ServiceStartupReview["development_sources"];
  sourceRevisions: ServiceStartupReview["source_revisions"];
};

interface StartupFact {
  key: string;
  label: string;
  value: string;
  code?: true;
  files?: string[];
  binding?: StartupValue;
}

interface StartupFactChange {
  key: string;
  before?: StartupFact;
  after?: StartupFact;
}

interface StartupResourceChange {
  kind: "added" | "changed" | "removed";
  resource: StartupResource;
  fields: StartupFactChange[];
  revisedFiles: string[];
}

export interface StartupChanges {
  changed: StartupResourceChange[];
  unchanged: StartupResource[];
}

// startupResources collects the facts a person can read about each entry.
// A shared file can cite many entries, so its matches remain scoped to the
// individual environment binding when rendered.
export function startupResources(review: ServiceStartupReview): StartupResource[] {
  return [
    ...Object.entries(review.setup.services).map(([key, launch]): StartupResource => ({
      kind: "service", id: "service:" + key, key, command: review.commands[key], launch,
      developmentSources: review.development_sources, sourceRevisions: review.source_revisions,
    })),
    ...Object.entries(review.setup.dependencies).map(([key, launch]): StartupResource => ({
      kind: "dependency", id: "dependency:" + key, key, launch,
      developmentSources: review.development_sources, sourceRevisions: review.source_revisions,
    })),
  ];
}

// startupValueText reads fragments in order without resolving development values.
function startupValueText(value: StartupValue): string {
  return value.map(({ source }) => {
    switch (source.kind) {
      case "literal": return source.value;
      case "project_file": return source.value;
      case "development_env": return source.value + " from your launch environment";
      case "service_address": return "assigned " + source.value.listener.toUpperCase() + " " +
        source.value.format + " for " + source.value.service_key;
      case "dependency_address": return "assigned " + source.value.format + " for " + source.value.dependency_key;
    }
  }).join("");
}

// startupEnvironment lists destination names, their value descriptions, and
// the entry's committed files that name each requested development variable.
function startupEnvironment(resource: StartupResource) {
  return Object.entries(resource.launch.env).sort(([a], [b]) => a.localeCompare(b)).map(([name, binding]) => {
    const [first] = binding;
    const sameName = binding.length === 1 && first.source.kind === "development_env" && first.source.value === name;
    const names = new Set(binding.flatMap(({ source }) => source.kind === "development_env" ? [source.value] : []));
    const citations = names.size === 0 ? [] : [...new Set(resource.launch.sources.map(({ file }) => file))]
      .filter((file) => resource.developmentSources[file]?.some((found) => names.has(found)))
      .sort();
    return { name, binding, value: sameName ? "from your launch environment" : startupValueText(binding), citations };
  });
}

// startupDependencies lists containers whose assigned address the command uses.
export function startupDependencies(resource: StartupResource): string[] {
  if (resource.kind === "dependency") return [];
  return [...new Set([...resource.launch.args, ...Object.values(resource.launch.env)].flatMap((value) =>
    value.flatMap(({ source }) => source.kind === "dependency_address" ? [source.value.dependency_key] : [])))].sort();
}

// startupReadinessText describes the actual probe without inventing an address.
function startupReadinessText(launch: ServiceLaunch): string {
  const { check, listener } = launch.readiness;
  return check.kind === "http" ? check.value + " answers on its assigned HTTP port."
    : "The assigned " + listener.toUpperCase() + " port accepts a connection.";
}

// startupFacts describes each independently comparable input, keeping ordered
// arguments, named bindings and the entry's own sources distinct.
export function startupFacts(resource: StartupResource): StartupFact[] {
  const dependencies = startupDependencies(resource);
  const facts: StartupFact[] = resource.kind === "service" ? [
    { key: "command", label: "Command package", value: "./" + resource.command, code: true },
    { key: "ready", label: "Ready when", value: startupReadinessText(resource.launch) },
    { key: "listeners", label: "Listeners", value: [...resource.launch.listeners].sort().map((kind) => kind.toUpperCase()).join(", ") },
    ...(dependencies.length === 0 ? [] : [{ key: "needs", label: "Needs", value: new Intl.ListFormat().format(dependencies) }]),
  ] : [
    { key: "image", label: "Container image", value: resource.launch.image, code: true },
    { key: "port", label: "Port", value: String(resource.launch.port), code: true },
    { key: "state", label: "Local state", value: resource.launch.data_dir, code: true },
  ];
  resource.launch.args.forEach((binding, index) => {
    facts.push({ key: "arg:" + index, label: "Argument " + (index + 1), value: startupValueText(binding), code: true, binding });
  });
  const environment = startupEnvironment(resource);
  for (const field of environment) {
    facts.push({ key: "env:" + field.name, label: field.name, value: field.value, files: field.citations, binding: field.binding });
  }
  const sourceLabels = resource.launch.sources.map(({ file, section }) => file + " · " + section);
  facts.push({ key: "sources", label: "Configuration", value: [...new Set(sourceLabels)].sort().join("\n") });
  return facts;
}

// compareStartup compares the reviewed entries and pinned files. An entry
// changes when a launch field or a file cited by that entry changes.
export function compareStartup(proposal: ServiceStartupReview, previous: ServiceStartupReview): StartupChanges {
  const before = new Map(startupResources(previous).map((item) => [item.id, item]));
  const changed: StartupResourceChange[] = [];
  const unchanged: StartupResource[] = [];
  for (const resource of startupResources(proposal)) {
    const earlier = before.get(resource.id);
    if (earlier === undefined) {
      changed.push({ kind: "added", resource, fields: [], revisedFiles: [] });
      continue;
    }
    before.delete(resource.id);
    const oldFields = new Map(startupFacts(earlier).map((fact) => [fact.key, fact]));
    const fields: StartupFactChange[] = [];
    for (const fact of startupFacts(resource)) {
      const old = oldFields.get(fact.key);
      if (old === undefined || fact.value !== old.value ||
          JSON.stringify(fact.binding) !== JSON.stringify(old.binding) ||
          JSON.stringify(fact.files) !== JSON.stringify(old.files)) {
        fields.push({ key: fact.key, before: old, after: fact });
      }
      oldFields.delete(fact.key);
    }
    for (const old of oldFields.values()) fields.push({ key: old.key, before: old });
    const priorPaths = new Set(earlier.launch.sources.map(({ file }) => file));
    const revisedFiles = [...new Set(resource.launch.sources.map(({ file }) => file))].filter((file) =>
      priorPaths.has(file) && earlier.sourceRevisions[file] !== resource.sourceRevisions[file]).sort();
    if (fields.length > 0 || revisedFiles.length > 0) {
      changed.push({ kind: "changed", resource, fields, revisedFiles });
    } else {
      unchanged.push(resource);
    }
  }
  for (const resource of before.values()) changed.push({ kind: "removed", resource, fields: [], revisedFiles: [] });
  return { changed, unchanged };
}
