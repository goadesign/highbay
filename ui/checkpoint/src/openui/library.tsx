// Package openui defines the Highbay Decision Studio component library using
// @openuidev/react-lang and Zod v4 schemas, validates completed CP1 OpenUI
// compositions against the active Change Card, and exports the catalog prompt.

import React from "react";
import { z } from "zod";
import {
  createLibrary,
  createParser,
  defineComponent,
  Renderer,
} from "@openuidev/react-lang";
import {
  QuestionCustomAnswerRow,
  QuestionExplanation,
  QuestionMoreInfoButton,
  QuestionStatusIndicator,
} from "../components/question-controls";
import {
  Alert,
  Badge,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  ChoiceGroup,
  ResponsiveTable,
} from "../components/shadcn";
import { answerNeedsProcessing, useCP1Draft } from "../context/cp1-draft";
import { AmbiguityQuestion, ChangeCardResult } from "../types";

interface ElementNodeLike {
  type?: string;
  typeName?: string;
  props?: Record<string, unknown>;
  partial?: boolean;
  hasDynamicProps?: boolean;
}

// DecisionWorkspace assigns at most one rendered choice group to a question.
// Additional instruments can still explain the same decision.
const ShowsQuestionChoices = React.createContext(true);

// questionIndex identifies a question controlled by a decision instrument.
// The validator checks every index against the card before rendering.
function questionIndex(node: unknown): number | undefined {
  if (node === null || typeof node !== "object" || !("typeName" in node) ||
    (node.typeName !== "PolicySimulatorTable" && node.typeName !== "AmbiguityChoiceCard") ||
    !("props" in node) || node.props === null || typeof node.props !== "object" ||
    !("ambiguityIndex" in node.props)) {
    return undefined;
  }
  const { ambiguityIndex } = node.props;
  return typeof ambiguityIndex === "number" ? ambiguityIndex : undefined;
}

// unwrapProps extracts the evaluated props object from a nested OpenUI ElementNode.
function unwrapProps<T>(item: unknown): T | null {
  if (!item || typeof item !== "object") {
    return null;
  }
  const candidate = item as ElementNodeLike;
  if (candidate.type === "element" && candidate.props && typeof candidate.props === "object") {
    return candidate.props as unknown as T;
  }
  return item as T;
}

// PolicySimulatorRow represents a single scenario row inside a PolicySimulatorTable.
export const PolicySimulatorRow = defineComponent({
  name: "PolicySimulatorRow",
  props: z.strictObject({
    scenario: z.string().min(1),
    inputSummary: z.string().min(1),
    outcomes: z.array(z.string().trim().min(1)).min(1),
    exampleIndex: z.number().int().min(1).optional(),
  }),
  description:
    "A scenario row in PolicySimulatorTable. outcomes must provide one non-empty outcome string per option of the parent ambiguity in exact option order; exampleIndex is an optional 1-based index into examples.",
  component: () => null,
});

// OpenUIQuestionControls renders More info, Updating plan / Retry status,
// option radio rows, and inline custom-answer entry inside an OpenUI card.
function OpenUIQuestionControls({
  amb,
  selectedOption,
  controlsDisabled,
}: {
  amb: AmbiguityQuestion;
  selectedOption: string;
  controlsDisabled: boolean;
}) {
  const draft = useCP1Draft();
  if (!draft) {
    return null;
  }
  const explanation = amb.explanation?.trim() ?? "";
  const infoOpen = Boolean(draft.expandedInfoIds?.[amb.id]);
  const rowError = draft.questionErrorsById?.get(amb.id);
  const isUpdating =
    rowError === undefined &&
    (Boolean(draft.updatingQuestionIds?.has(amb.id)) ||
      (selectedOption.trim() !== "" && answerNeedsProcessing(amb, selectedOption)));
  const isCustomSelected =
    selectedOption.trim() !== "" && !amb.options.includes(selectedOption);
  const customInputValue =
    draft.customAnswerInputs &&
    Object.prototype.hasOwnProperty.call(draft.customAnswerInputs, amb.id)
      ? draft.customAnswerInputs[amb.id]
      : isCustomSelected
      ? selectedOption
      : "";

  return (
    <div className="highbay-openui-question-controls" data-updating={isUpdating ? "true" : undefined}>
      {(explanation !== "" && draft.onToggleQuestionInfo !== undefined) ||
      rowError !== undefined ||
      isUpdating ? (
        <div className="highbay-question-header">
          <div className="highbay-question-prompt-wrap">
            {explanation !== "" && draft.onToggleQuestionInfo !== undefined ? (
              <>
                <QuestionMoreInfoButton
                  questionId={amb.id}
                  questionText={amb.question}
                  controlsId={"highbay-openui-info-" + amb.id}
                  open={infoOpen}
                  idPrefix="highbay-openui-info-btn-"
                  onToggle={() => draft.onToggleQuestionInfo?.(amb.id)}
                />
                <QuestionExplanation
                  id={"highbay-openui-info-" + amb.id}
                  text={explanation}
                  open={infoOpen}
                  onReveal={() => draft.onToggleQuestionInfo?.(amb.id, true)}
                />
              </>
            ) : null}
          </div>
          <QuestionStatusIndicator
            questionId={amb.id}
            questionText={amb.question}
            error={rowError}
            isUpdating={isUpdating}
            canResend={!Boolean(draft.questionSyncPending)}
            disabled={controlsDisabled}
            onRetry={() => draft.onRetryQuestionAnswer?.(amb.id)}
          />
        </div>
      ) : null}

      <ChoiceGroup
        label={amb.question}
        options={amb.options}
        selected={amb.options.includes(selectedOption) ? selectedOption : ""}
        disabled={controlsDisabled}
        onSelect={(option) => {
          draft.onCustomInputChange?.(amb.id, undefined);
          draft.setAnswer(amb.id, option);
        }}
        optionAttributes={(option) => ({
          "data-ambiguity-id": amb.id,
          "data-option": option,
          "data-openui-ambiguity-id": amb.id,
          "data-openui-option": option,
        })}
      />

      {draft.onCustomInputChange !== undefined && draft.onApplyCustomAnswer !== undefined ? (
        <QuestionCustomAnswerRow
          question={amb}
          selected={selectedOption}
          customInputValue={customInputValue}
          isUpdating={isUpdating}
          hasError={rowError !== undefined}
          disabled={controlsDisabled}
          onInputChange={(val) => draft.onCustomInputChange?.(amb.id, val)}
          onApply={() => draft.onApplyCustomAnswer?.(amb.id)}
        />
      ) : null}
    </div>
  );
}

// PolicySimulatorTable renders an interactive option toggle and responsive comparison matrix.
export const PolicySimulatorTable = defineComponent({
  name: "PolicySimulatorTable",
  props: z.strictObject({
    title: z.string().min(1),
    ambiguityIndex: z.number().int().min(1),
    rows: z.array(PolicySimulatorRow.ref).min(1),
  }),
  description:
    "Interactive policy comparison table bound to a 1-based ambiguityIndex (1..N in ambiguities). Toggling an option updates the canonical CP1 answer draft and highlights the active outcome column.",
  component: ({ props }) => {
    const draft = useCP1Draft();
    const showsChoices = React.useContext(ShowsQuestionChoices);
    const idx = typeof props.ambiguityIndex === "number" ? props.ambiguityIndex - 1 : -1;
    const amb = draft && Array.isArray(draft.card.ambiguities) ? draft.card.ambiguities[idx] : undefined;
    if (!amb || !draft) {
      return null;
    }

    const selectedOption = Object.prototype.hasOwnProperty.call(draft.draftAnswers, amb.id)
      ? draft.draftAnswers[amb.id]
      : "";
    const selectedIdx = amb.options.indexOf(selectedOption);
    const controlsDisabled = Boolean(draft.rpcInFlight);
    const rawRows = Array.isArray(props.rows) ? props.rows : [];

    return (
      <Card
        id={showsChoices ? "highbay-question-" + amb.id : undefined}
        className="highbay-openui-card"
        data-openui-component="PolicySimulatorTable"
        data-openui-ambiguity-index={String(props.ambiguityIndex)}
      >
        <CardHeader>
          <div className="highbay-field-row">
            <CardTitle>{props.title}</CardTitle>
            <Badge>{"Question " + String(props.ambiguityIndex)}</Badge>
          </div>
          {showsChoices ? <CardDescription>{amb.question}</CardDescription> : null}
        </CardHeader>
        <CardContent>
          {showsChoices ? (
            <OpenUIQuestionControls
              amb={amb}
              selectedOption={selectedOption}
              controlsDisabled={controlsDisabled}
            />
          ) : null}
          <ResponsiveTable ariaLabel={props.title}>
            <thead>
              <tr>
                <th scope="col">Scenario</th>
                <th scope="col">Input</th>
                {amb.options.map((opt, optIdx) => (
                  <th
                    key={opt}
                    scope="col"
                    className={optIdx === selectedIdx ? "shadcn-cell-active" : ""}
                  >
                    {opt}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rawRows.map((rawRow, rIdx) => {
                const row = unwrapProps<{
                  scenario?: string;
                  inputSummary?: string;
                  outcomes?: string[];
                  exampleIndex?: number;
                }>(rawRow);
                if (!row) {
                  return null;
                }
                const outcomes = Array.isArray(row.outcomes) ? row.outcomes : [];
                const exItem =
                  typeof row.exampleIndex === "number"
                    ? draft.draftExamples[row.exampleIndex - 1]
                    : undefined;
                return (
                  <tr key={String(rIdx)}>
                    <td data-label="Scenario">
                      <strong>{row.scenario || ""}</strong>
                      {exItem ? (
                        <div>
                          <Badge>{"Example " + String(row.exampleIndex)}</Badge>
                        </div>
                      ) : null}
                    </td>
                    <td data-label="Input">{row.inputSummary || ""}</td>
                    {amb.options.map((opt, optIdx) => (
                      <td
                        key={opt}
                        data-label={opt}
                        className={optIdx === selectedIdx ? "shadcn-cell-active" : ""}
                      >
                        {outcomes[optIdx] || "—"}
                      </td>
                    ))}
                  </tr>
                );
              })}
            </tbody>
          </ResponsiveTable>
        </CardContent>
      </Card>
    );
  },
});

// AmbiguityChoiceCard renders a focused decision card for a single 1-based ambiguity.
export const AmbiguityChoiceCard = defineComponent({
  name: "AmbiguityChoiceCard",
  props: z.strictObject({
    ambiguityIndex: z.number().int().min(1),
    rationale: z.string().optional(),
  }),
  description:
    "Focused decision card bound to a 1-based ambiguityIndex (1..N in ambiguities) with optional domain trade-off rationale.",
  component: ({ props }) => {
    const draft = useCP1Draft();
    const showsChoices = React.useContext(ShowsQuestionChoices);
    const idx = typeof props.ambiguityIndex === "number" ? props.ambiguityIndex - 1 : -1;
    const amb = draft && Array.isArray(draft.card.ambiguities) ? draft.card.ambiguities[idx] : undefined;
    if (!amb || !draft || (!showsChoices && !props.rationale)) {
      return null;
    }

    const selectedOption = Object.prototype.hasOwnProperty.call(draft.draftAnswers, amb.id)
      ? draft.draftAnswers[amb.id]
      : "";
    const controlsDisabled = Boolean(draft.rpcInFlight);

    return (
      <Card
        id={showsChoices ? "highbay-question-" + amb.id : undefined}
        className="highbay-openui-card"
        data-openui-component="AmbiguityChoiceCard"
        data-openui-ambiguity-index={String(props.ambiguityIndex)}
      >
        <CardHeader>
          <div className="highbay-field-row">
            <CardTitle>{showsChoices ? amb.question : "Question " + String(props.ambiguityIndex) + " rationale"}</CardTitle>
          </div>
          {props.rationale ? <CardDescription>{props.rationale}</CardDescription> : null}
        </CardHeader>
        {showsChoices ? (
          <CardContent>
            <OpenUIQuestionControls
              amb={amb}
              selectedOption={selectedOption}
              controlsDisabled={controlsDisabled}
            />
          </CardContent>
        ) : null}
      </Card>
    );
  },
});

// WorkflowStep renders a single step in a WorkflowTimeline.
export const WorkflowStep = defineComponent({
  name: "WorkflowStep",
  props: z.strictObject({
    step: z.string().min(1),
    actor: z.string().min(1),
    detail: z.string().min(1),
    gate: z.string().optional(),
  }),
  description: "A single workflow step showing the step name, actor, detail, and optional policy gate.",
  component: ({ props }) => (
    <li className="highbay-timeline-step" data-openui-component="WorkflowStep">
      <div className="highbay-field-row">
        <strong>{props.step}</strong>
        <Badge>{props.actor}</Badge>
        {props.gate ? <Badge variant="accent">Gate: {props.gate}</Badge> : null}
      </div>
      <p>{props.detail}</p>
    </li>
  ),
});

// WorkflowTimeline renders an ordered sequence of WorkflowStep items.
export const WorkflowTimeline = defineComponent({
  name: "WorkflowTimeline",
  props: z.strictObject({
    title: z.string().min(1),
    steps: z.array(WorkflowStep.ref).min(1),
  }),
  description: "Ordered workflow sequence illustrating how actors and policy gates interact.",
  component: ({ props, renderNode }) => (
    <Card className="highbay-openui-card" data-openui-component="WorkflowTimeline">
      <CardHeader>
        <CardTitle>{props.title}</CardTitle>
      </CardHeader>
      <CardContent>
        <ol className="highbay-timeline">{renderNode(props.steps)}</ol>
      </CardContent>
    </Card>
  ),
});

// ImpactCallout renders a domain invariant or risk highlight banner.
export const ImpactCallout = defineComponent({
  name: "ImpactCallout",
  props: z.strictObject({
    variant: z.enum(["info", "warning"]),
    title: z.string().min(1),
    summary: z.string().min(1),
  }),
  description: "Callout banner highlighting a preserved contract invariant or architectural trade-off.",
  component: ({ props }) => (
    <Alert
      variant={props.variant === "warning" ? "warning" : "default"}
      data-openui-component="ImpactCallout"
    >
      <strong>{props.title}: </strong>
      {props.summary}
    </Alert>
  ),
});

// DecisionWorkspace is the root OpenUI container for CP1 decision instruments.
export const DecisionWorkspace = defineComponent({
  name: "DecisionWorkspace",
  props: z.strictObject({
    title: z.string().min(1),
    children: z
      .array(
        z.union([
          PolicySimulatorTable.ref,
          AmbiguityChoiceCard.ref,
          WorkflowTimeline.ref,
          ImpactCallout.ref,
        ])
      )
      .min(1),
  }),
  description:
    "Root container for a Highbay CP1 Decision Workspace combining policy simulators, decision cards, workflow timelines, and impact callouts.",
  component: ({ props, renderNode }) => {
    const draft = useCP1Draft();
    const questions = new Set<number>();
    const instruments = props.children.map((child, index) => {
      const question = questionIndex(child);
      const showsChoices = question !== undefined && !questions.has(question);
      if (question !== undefined) questions.add(question);
      return <ShowsQuestionChoices.Provider key={index} value={showsChoices}>
        {renderNode(child)}
      </ShowsQuestionChoices.Provider>;
    });
    return (
      <div className="highbay-decision-workspace" data-openui-component="DecisionWorkspace">
        <div className="highbay-field-row">
          <h3>{props.title}</h3>
          <Badge variant="outline">Model-Proposed Illustration</Badge>
        </div>
        {questions.size > 0 ? <p className="shadcn-card-desc">
          Compare the proposed options. Your selection becomes your draft answer.
        </p> : null}
        {draft?.localExamplesEdited ? (
          <Alert id="highbay-openui-local-edit-notice" variant="warning">
            <strong>Local Examples Modified: </strong>
            You have edited the confirmation examples below. Instruments in this workspace reflect
            the model-proposed illustration for the saved revision until the change is re-analyzed.
          </Alert>
        ) : null}
        <div className="highbay-decision-grid">{instruments}</div>
      </div>
    );
  },
});

// highbayDecisionLibrary is the canonical OpenUI component library for Highbay CP1.
export const highbayDecisionLibrary = createLibrary({
  root: "DecisionWorkspace",
  components: [
    DecisionWorkspace,
    PolicySimulatorTable,
    PolicySimulatorRow,
    AmbiguityChoiceCard,
    WorkflowTimeline,
    WorkflowStep,
    ImpactCallout,
  ],
  componentGroups: [
    {
      name: "CP1 Decision Instruments",
      components: [
        "DecisionWorkspace",
        "PolicySimulatorTable",
        "PolicySimulatorRow",
        "AmbiguityChoiceCard",
        "WorkflowTimeline",
        "WorkflowStep",
        "ImpactCallout",
      ],
      notes: [
        "Always start with root = DecisionWorkspace(title, children).",
        "ambiguityIndex is a 1-based integer index (1..N) into the ambiguities array of the analysis you send.",
        "exampleIndex is an optional 1-based integer index (1..M) into the examples array of the analysis you send.",
        "In PolicySimulatorRow, outcomes must be a string array with the exact same length and order as the referenced ambiguity's options array.",
        "Never emit Query(), Mutation(), $variables, or @Action steps.",
      ],
    },
  ],
});

const highbayDecisionParser = createParser(
  highbayDecisionLibrary.toJSONSchema(),
  highbayDecisionLibrary.root
);

const schemaToComponentName = new Map<unknown, string>(
  Object.values(highbayDecisionLibrary.components).map((comp) => [comp.props, comp.name])
);

// allowedSlotComponentNames inspects a Zod v4 property schema and returns the
// allowed component names when the property is a component reference slot.
function allowedSlotComponentNames(propSchema: unknown): string[] | null {
  const def = (propSchema as { _zod?: { def?: Record<string, unknown> } })?._zod?.def;
  if (!def) {
    return null;
  }
  if (def.type === "array") {
    return allowedSlotComponentNames(def.element ?? def.innerType);
  }
  if (def.type === "union" && Array.isArray(def.options)) {
    const names = def.options
      .map((opt) => schemaToComponentName.get(opt))
      .filter((n): n is string => typeof n === "string");
    return names.length > 0 ? names : null;
  }
  const single = schemaToComponentName.get(propSchema);
  return single ? [single] : null;
}

export type OpenUIValidationResult = { ok: true; questionIndices: ReadonlySet<number> }
  | { ok: false; error: string };

// projectAndValidateNode recursively verifies that an AST ElementNode matches
// its parent slot's allowed component types, satisfies its canonical Zod v4
// props schema, and obeys the active Change Card's ordinal and option bounds.
function projectAndValidateNode(
  node: unknown,
  allowedTypes: string[],
  card: ChangeCardResult,
  parentAmbiguity?: { id: string; options: string[] }
): { ok: true; projectedProps: Record<string, unknown> } | { ok: false; error: string } {
  if (!node || typeof node !== "object") {
    return { ok: false, error: "OpenUI element node must be an object." };
  }
  const el = node as ElementNodeLike;
  if (
    el.type !== "element" ||
    el.partial !== false ||
    typeof el.typeName !== "string" ||
    !el.props ||
    typeof el.props !== "object" ||
    Array.isArray(el.props)
  ) {
    return {
      ok: false,
      error: "OpenUI slot contains a non-component element.",
    };
  }
  if (!allowedTypes.includes(el.typeName)) {
    return {
      ok: false,
      error:
        "Unsupported component type " +
        el.typeName +
        " (allowed: " +
        allowedTypes.join(", ") +
        ").",
    };
  }
  const compDef = highbayDecisionLibrary.components[el.typeName];
  if (!compDef) {
    return { ok: false, error: "Unknown OpenUI component " + el.typeName + "." };
  }

  const ambiguities = Array.isArray(card.ambiguities) ? card.ambiguities : [];
  const examples = Array.isArray(card.examples) ? card.examples : [];
  let resolvedAmbiguity = parentAmbiguity;

  if (el.typeName === "AmbiguityChoiceCard" || el.typeName === "PolicySimulatorTable") {
    const ambIdx = el.props.ambiguityIndex;
    if (
      typeof ambIdx !== "number" ||
      !Number.isInteger(ambIdx) ||
      ambIdx < 1 ||
      ambIdx > ambiguities.length
    ) {
      return {
        ok: false,
        error:
          el.typeName +
          " ambiguityIndex " +
          String(ambIdx) +
          " is out of bounds (valid range: 1.." +
          ambiguities.length +
          ").",
      };
    }
    resolvedAmbiguity = ambiguities[ambIdx - 1];
  }

  const projectedProps: Record<string, unknown> = { ...el.props };
  const shape = (compDef.props as { shape?: Record<string, unknown> }).shape || {};
  for (const [propKey, propSchema] of Object.entries(shape)) {
    const slotTypes = allowedSlotComponentNames(propSchema);
    if (!slotTypes) {
      continue;
    }
    const rawChildren = el.props[propKey];
    if (!Array.isArray(rawChildren)) {
      return {
        ok: false,
        error: el.typeName + "." + propKey + " must be an array of components.",
      };
    }
    const projectedChildren: Record<string, unknown>[] = [];
    for (let i = 0; i < rawChildren.length; i++) {
      const childRes = projectAndValidateNode(
        rawChildren[i],
        slotTypes,
        card,
        resolvedAmbiguity
      );
      if (!childRes.ok) {
        return childRes;
      }
      projectedChildren.push(childRes.projectedProps);
    }
    projectedProps[propKey] = projectedChildren;
  }

  const zodRes = compDef.props.safeParse(projectedProps);
  if (!zodRes.success) {
    return {
      ok: false,
      error:
        el.typeName +
        " props failed schema validation: " +
        zodRes.error.issues.map((iss: { message: string }) => iss.message).join("; "),
    };
  }

  if (el.typeName === "PolicySimulatorRow") {
    const outcomes = projectedProps.outcomes as string[];
    if (!resolvedAmbiguity || outcomes.length !== resolvedAmbiguity.options.length) {
      const wantLen = resolvedAmbiguity ? resolvedAmbiguity.options.length : 0;
      const ambId = resolvedAmbiguity ? resolvedAmbiguity.id : "unknown";
      return {
        ok: false,
        error:
          "PolicySimulatorRow outcomes must have exactly " +
          wantLen +
          " non-empty strings matching ambiguity " +
          ambId +
          " options.",
      };
    }
    const exIdx = projectedProps.exampleIndex;
    if (exIdx !== undefined) {
      if (
        typeof exIdx !== "number" ||
        !Number.isInteger(exIdx) ||
        exIdx < 1 ||
        exIdx > examples.length
      ) {
        return {
          ok: false,
          error:
            "PolicySimulatorRow exampleIndex " +
            String(exIdx) +
            " is out of bounds (valid range: 1.." +
            examples.length +
            ").",
        };
      }
    }
  }

  return { ok: true, projectedProps };
}

// validateCompletedOpenUI validates a settled openui-lang program against both
// the Highbay Decision Library schema and the active ChangeCardResult's
// 1-based ambiguity/example ordinals and option counts.
export function validateCompletedOpenUI(
  program: string,
  card: ChangeCardResult
): OpenUIValidationResult {
  if (
    card.ui_composition &&
    card.ui_composition.composed_for_revision !== card.request_revision
  ) {
    return {
      ok: false,
      error:
        "ui_composition composed_for_revision (" +
        card.ui_composition.composed_for_revision +
        ") does not match card.request_revision (" +
        card.request_revision +
        ").",
    };
  }
  const trimmed = (program || "").trim();
  if (!trimmed) {
    return { ok: false, error: "OpenUI program is empty." };
  }
  const parsed = highbayDecisionParser.parse(trimmed);
  if (!parsed.root || parsed.root.typeName !== highbayDecisionLibrary.root) {
    return {
      ok: false,
      error: "OpenUI program must define root = DecisionWorkspace(...).",
    };
  }
  if (parsed.meta.incomplete) {
    return {
      ok: false,
      error: "OpenUI program is incomplete (unclosed expression or statement).",
    };
  }
  if (parsed.meta.unresolved.length > 0) {
    return {
      ok: false,
      error: "OpenUI program has unresolved references: " + parsed.meta.unresolved.join(", "),
    };
  }
  if (parsed.meta.orphaned.length > 0) {
    return {
      ok: false,
      error: "OpenUI program has orphaned statements: " + parsed.meta.orphaned.join(", "),
    };
  }
  const discarded = (parsed.meta as { discarded?: unknown[] }).discarded;
  if (Array.isArray(discarded) && discarded.length > 0) {
    return {
      ok: false,
      error: "OpenUI program contains discarded statements or trailing tokens.",
    };
  }
  if (parsed.meta.errors.length > 0) {
    return {
      ok: false,
      error:
        "OpenUI schema validation failed: " +
        parsed.meta.errors.map((e) => e.message).join("; "),
    };
  }
  if (
    parsed.queryStatements.length > 0 ||
    parsed.mutationStatements.length > 0 ||
    Object.keys(parsed.stateDeclarations || {}).length > 0
  ) {
    return {
      ok: false,
      error: "OpenUI Query, Mutation, and $state declarations are not permitted in CP1 compositions.",
    };
  }

  const rootCheck = projectAndValidateNode(
    parsed.root,
    [highbayDecisionLibrary.root || "DecisionWorkspace"],
    card
  );
  if (!rootCheck.ok) {
    return { ok: false, error: rootCheck.error };
  }
  const questionIndices = new Set<number>();
  const children = parsed.root.props.children;
  if (Array.isArray(children)) {
    for (const child of children) {
      const index = questionIndex(child);
      if (index !== undefined) questionIndices.add(index);
    }
  }
  return { ok: true, questionIndices };
}

// generateDecisionCatalogMarkdown exports the OpenUI component catalog that the
// highbay://golden-path resource serves to a coding agent composing the optional
// ui_composition of a propose_change or revise_change analysis.
export function generateDecisionCatalogMarkdown(): string {
  return highbayDecisionLibrary.prompt({
    preamble:
      "When emitting `ui_composition` for a Highbay CP1 Change Card, write a valid `openui-lang` program starting with `root = DecisionWorkspace(...)` using ONLY the components below.",
    additionalRules: [
      "Refer to ambiguities ONLY by 1-based `ambiguityIndex` (1..N matching the `ambiguities` array order in the analysis you send). Never invent `<change_id>-ambiguity-NN` IDs.",
      "Refer to confirmation examples ONLY by 1-based `exampleIndex` (1..M matching the `examples` array order in the analysis you send).",
      "In `PolicySimulatorRow`, `outcomes` MUST be a string array with one non-empty outcome string per option in the exact order of `ambiguities[ambiguityIndex - 1].options`.",
      "Never emit `Query(...)`, `Mutation(...)`, `$variables`, or `@Action` steps.",
    ],
    examples: [
      [
        "Example — Rollback autonomy ambiguity with 2 options and 2 scenarios:",
        "root = DecisionWorkspace(\"Remediation Rollback Policy\", [sim, callout])",
        "sim = PolicySimulatorTable(\"Rollback Approval Matrix\", 1, [row1, row2])",
        "row1 = PolicySimulatorRow(\"Staging service rollback\", \"rollback_staging on api-gateway\", [\"Autonomous self-healing\", \"Pauses at Confirmation\"], 1)",
        "row2 = PolicySimulatorRow(\"Production service rollback\", \"rollback_production on api-gateway\", [\"Pauses at Confirmation for on-call\", \"Pauses at Confirmation for on-call\"], 2)",
        "callout = ImpactCallout(\"info\", \"Tenant Isolation Invariant\", \"Cross-tenant incident and deploy lookups continue to return 403 Forbidden.\")",
      ].join("\n"),
    ],
  });
}

export { Renderer };
