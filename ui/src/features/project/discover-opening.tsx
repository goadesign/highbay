// Discover asks what the owner wants to do before it asks for a request.
import React, { useLayoutEffect, useRef, useState } from "react";
import { draftKey, saveStoredValue, storedValue } from "../../browser-storage";
import {
  checkoutSetupStep, needsServiceChoice, resolveServiceSelection, shortCommit, type AdoptionService, type BoundaryReview,
} from "../../domain/adoption";
import { designStartNotice } from "../../domain/start-notice";
import { checkoutOwnerStep, stoppedCheckName } from "../../domain/checkout-recovery";
import type { DiscoverIntent } from "../../domain/journey";
import type { WorkspaceAdoption } from "../../types";
import type { AdoptionController } from "../../workspace-adoption-controller";
import { Button, DetailPane, Icon, LinkButton, WorkspaceWriteButton } from "../../ui";
import { ServiceBoundaryReview, ServiceChoiceSection } from "./adoption-panel";

// RequestSendStatus is what the request form's controller tells the page
// that holds the form. unsettled is true while a send waits for its reply or
// after a lost reply the person has not checked yet; the page then keeps the
// form open. message is the form's own message, null when it has none, and
// clearMessage drops it.
export interface RequestSendStatus {
  unsettled: boolean;
  message: string | null;
  clearMessage: () => void;
}

// DiscoverGoal selects the inputs shown before the owner authorizes work.
type DiscoverGoal = "start" | "feature" | "migration";

// StoredDiscoverGoal ties a goal chosen during a service-boundary review to
// that exact checked commit and check op_id, so a new commit or check forces a
// fresh review before submitting instead of reusing an earlier choice.
interface StoredDiscoverGoal {
  kind: DiscoverGoal;
  reviewKey?: string;
}

// boundaryReviewKey uniquely identifies one passing service-boundary check.
function boundaryReviewKey(review: BoundaryReview | undefined): string | undefined {
  return review === undefined ? undefined : `${review.baseline.commit}:${review.baseline.op_id}`;
}

// parseStoredGoal restores either a plain layout choice ("feature" / "migration")
// or a boundary-review choice scoped to a specific commit and check op_id.
function parseStoredGoal(saved: string | null): StoredDiscoverGoal {
  if (saved === "feature" || saved === "migration") return { kind: saved };
  if (saved?.startsWith("feature:")) return { kind: "feature", reviewKey: saved.slice("feature:".length) };
  if (saved?.startsWith("migration:")) return { kind: "migration", reviewKey: saved.slice("migration:".length) };
  return { kind: "start" };
}

// encodeStoredGoal formats a Discover choice for browser storage.
function encodeStoredGoal(goal: StoredDiscoverGoal): string {
  if (goal.kind === "start" || goal.reviewKey === undefined) return goal.kind;
  return `${goal.kind}:${goal.reviewKey}`;
}

// ExistingRepositoryOpening connects observed repository facts to preview,
// feature entry and standalone migration without changing a feature draft.
// recoveryOffered says the check card below offers the step that unblocks
// this commit, which is then the page's main action: the migration's start
// stays available with less emphasis. requestSend says whether the request
// form's request is unsettled, which keeps the form open in this view, and
// carries the form's message.
export function ExistingRepositoryOpening({
  scope, projectName, adoption, controller, disabled, review, discoverIntent, onClearDiscoverIntent,
  renderComposer, requestSend, renderReadiness, recoveryOffered,
}: {
  scope: string;
  projectName: string;
  adoption: WorkspaceAdoption;
  controller: AdoptionController;
  disabled: boolean;
  review?: BoundaryReview;
  discoverIntent?: DiscoverIntent;
  onClearDiscoverIntent?: () => void;
  renderComposer: (keepImportsAt?: string) => React.ReactNode;
  requestSend: RequestSendStatus;
  renderReadiness?: (omitBaseline: boolean) => React.ReactNode;
  recoveryOffered: boolean;
}) {
  const viewKey = draftKey(scope, "discover-goal");
  const { repository } = adoption;
  const outside = repository.outside_service_design_packages;
  const plain = repository.class === "go";
  const layoutChoice = plain || repository.class === "goa_off_path";
  const canOfferMigration = review === undefined ? layoutChoice : review.findings.migration.type === "available";
  const importFixesAvailable = review !== undefined && review.findings.migration.type === "available";
  const currentReviewKey = boundaryReviewKey(review);
  // An addressed Discover intent opens in this tab using the same scoped goal
  // owner without reading or overwriting another tab's stored discover-goal.
  const [goal, setGoal] = useState<StoredDiscoverGoal>(() =>
    discoverIntent === "import-fixes"
      ? importFixesAvailable ? { kind: "migration", reviewKey: currentReviewKey } : { kind: "start" }
      : parseStoredGoal(storedValue(viewKey)),
  );
  const [syncedIntent, setSyncedIntent] = useState(discoverIntent);
  const [displacedReviewKey, setDisplacedReviewKey] = useState<string>();
  const [service, setService] = useState<AdoptionService>();
  const [comparison, setComparison] = useState<HTMLButtonElement>();
  const container = useRef<HTMLDivElement>(null);
  const featureButton = useRef<HTMLButtonElement>(null);
  const migrationButton = useRef<HTMLButtonElement>(null);
  const focus = useRef<DiscoverGoal>(undefined);
  const tabLocal = useRef(discoverIntent !== undefined);
  if (discoverIntent !== undefined) tabLocal.current = true;
  if (syncedIntent !== discoverIntent) {
    setSyncedIntent(discoverIntent);
    if (discoverIntent === "import-fixes") {
      setGoal(importFixesAvailable ? { kind: "migration", reviewKey: currentReviewKey } : { kind: "start" });
      setDisplacedReviewKey(undefined);
    }
  }
  const staleImportIntent = discoverIntent === "import-fixes" && !importFixesAvailable;
  const direct = !layoutChoice && review === undefined;
  const goalMatchesReview = currentReviewKey !== undefined && goal.reviewKey === currentReviewKey;
  const currentView: DiscoverGoal = direct ? "feature"
    : staleImportIntent ? "start"
    : review !== undefined
      ? goal.kind === "migration" && canOfferMigration && goalMatchesReview ? "migration"
      : goal.kind === "feature" && goalMatchesReview ? "feature"
      : "start"
    : goal.reviewKey !== undefined ? "start"
    : goal.kind === "migration" && !canOfferMigration ? "start"
    : goal.kind;
  // The request form stays open while its request is unsettled, even when a
  // check result arriving meanwhile would show the review: the check card
  // below stays current. A page opened with an unsettled request opens on the
  // form, so a lost reply's Check saved request stays in reach after a reload.
  // Back (show sets focus) or an addressed Discover intent still decides.
  // Once the request settles the page shows what the current checks call for.
  const previousView = useRef<DiscoverGoal>(requestSend.unsettled && discoverIntent === undefined ? "feature" : currentView);
  const view: DiscoverGoal = currentView === "start" && requestSend.unsettled && discoverIntent === undefined &&
    previousView.current === "feature" && focus.current === undefined ? "feature" : currentView;
  const serviceChoice = needsServiceChoice(adoption);
  const commit = repository.commit;
  const branch = repository.branch;
  // A check the owner stopped holds anything started on this commit. Each
  // view states that beside the step it offers: the request form beside
  // Save, the goals here, and the migration preview under What starts. The
  // check's own card then names only its state.
  const stopped = stoppedCheckName(adoption);
  // A migration started while the checks wait for the owner is saved, and
  // its planning waits for that step: What starts names it instead of
  // promising checks Highbay will not run on its own. The header above names
  // the checked-out commit, and the card that offers the step names its own.
  // A migration keeps the commit it starts from: after its tests failed,
  // Highbay runs them again only when the owner reruns them, and tests that
  // pass on a later commit leave this migration waiting on a changed
  // checkout. A request instead starts again from the commit with a fix, as
  // the request form says.
  // startNotice says what Start runs before planning, from the checkout's
  // step: a migration started here saves no request beside it.
  const startNotice = designStartNotice(adoption, { standalone: true });
  const ownerStep = checkoutSetupStep(adoption) === "fix_tests"
    ? "rerun the tests and they pass on this commit" : checkoutOwnerStep(adoption);
  const serviceRequired = serviceChoice && repository.main_packages.length > 0 &&
    (service === undefined || service.type === "existing" && !repository.main_packages.includes(service.value.package_dir));
  const action = controller.state.migration;

  useLayoutEffect(() => {
    const movedFrom = previousView.current;
    previousView.current = view;
    if (focus.current !== undefined) {
      if (view === "start") {
        const button = focus.current === "feature" ? featureButton.current : migrationButton.current;
        (button ?? featureButton.current)?.focus();
      } else {
        container.current?.querySelector<HTMLElement>("h1[tabindex='-1']")?.focus();
      }
      focus.current = undefined;
      return;
    }
    // When a changed commit or fresh boundary check displaces an open form or
    // preview back to the review screen, explain why once, bring the updated
    // heading and evidence into view even if focus moved, and restore dropped focus.
    if (movedFrom !== "start" && view === "start" && currentReviewKey !== undefined) {
      setDisplacedReviewKey(currentReviewKey);
      container.current?.scrollIntoView?.({ block: "start" });
      if (document.activeElement === document.body || document.activeElement === null) {
        container.current?.querySelector<HTMLElement>("h1[tabindex='-1']")?.focus({ preventScroll: true });
      }
    }
  }, [view, currentReviewKey]);

  function show(next: DiscoverGoal) {
    focus.current = next === "start" ? view : next;
    // A message about the form's last request is stale once the person moves on.
    requestSend.clearMessage();
    const nextGoal: StoredDiscoverGoal = next === "start"
      ? { kind: "start" }
      : { kind: next, reviewKey: currentReviewKey };
    setGoal(nextGoal);
    setDisplacedReviewKey(undefined);
    if (tabLocal.current) {
      // Keep navigation tab-local when this tab opened from an addressed
      // Discover intent so it never overwrites another tab's discover-goal.
      if (discoverIntent !== undefined) onClearDiscoverIntent?.();
      return;
    }
    saveStoredValue(viewKey, encodeStoredGoal(nextGoal));
  }

  async function startMigration() {
    if (commit === undefined || branch === undefined || serviceRequired || !canOfferMigration || disabled || action.pending !== null) return;
    const selectedService = serviceChoice ? resolveServiceSelection(repository.main_packages, service) : undefined;
    const check = review?.baseline.op_id;
    // This identity survives a reload or lost reply for the same exact input.
    const key = draftKey(scope, `migration.${JSON.stringify([branch, commit, selectedService, check])}`);
    const submissionKey = storedValue(key) ?? crypto.randomUUID();
    saveStoredValue(key, submissionKey);
    const result = await controller.startMigration({
      submission_key: submissionKey, branch, commit, service: selectedService, import_check_op_id: check,
    });
    if (result?.ok || result?.status === 400 || result?.status === 422) {
      if (storedValue(key) === submissionKey) saveStoredValue(key, null);
    }
    if (result?.ok && result.result.state !== "stopped") {
      if (discoverIntent !== undefined) onClearDiscoverIntent?.();
      else saveStoredValue(viewKey, null);
    }
  }

  const example = outside === undefined ? undefined : outside.example_dir === "." ? "the module root" : <code>{outside.example_dir}/</code>;
  const layoutHeading = plain ? "This Go module has no Goa design"
    : outside === undefined ? "This Goa project is missing part of Highbay’s Golden Path layout"
      : `${outside.count === 1 ? "One Goa design folder is" : `${outside.count} Goa design folders are`} outside Highbay’s Golden Path`;
  const compare = <LinkButton variant="text" onClick={(event) => setComparison(event.currentTarget)}>Compare layouts</LinkButton>;
  const featureLabel = "Request a change";
  const migrationLabel = review !== undefined ? "Fix imports first" : plain ? "Plan a Goa design" : "Plan a move to the Golden Path";
  const startLabel = review !== undefined ? "Start planning boundary fixes" : plain ? "Start planning the Goa design" : "Start migration";
  const featureDetail = review !== undefined
    ? `Keep ${review.findings.total === 1 ? "this exception" : "these exceptions"} when you submit. Highbay still blocks new violations.`
    : plain ? "Describe a feature or fix. Draft the Goa design with your change, or review it first."
      : "Describe a feature or fix. Include the layout move with it, or migrate first.";
  const migrationDetail = review !== undefined ? "Review a separate migration before planning starts."
    : plain ? "Review a Goa design for an existing Go program or a new service. Nothing changes yet."
      : "Review file moves on their own, without a feature request. Nothing changes yet.";

  return (
    <div className="discover-opening" data-repository-discover={!direct || undefined} ref={container}>
      <header className="discover-repository">
        <strong>{projectName}</strong>
        {branch === undefined ? null : <code>{branch}</code>}
        {branch === undefined || commit === undefined ? null : <span aria-hidden="true">·</span>}
        {commit === undefined ? null : <code title={commit}>{shortCommit(commit)}</code>}
      </header>
      {view !== "start" && !direct ? (
        <div className="discover-return"><LinkButton variant="text" onClick={() => show("start")}>
          ← Back
        </LinkButton>{layoutChoice && review === undefined ? compare : null}</div>
      ) : null}
      {staleImportIntent && review === undefined ? (
        <p className="discover-goals-note" role="status">
          There is no pending service boundary review on{" "}
          {commit === undefined ? "this checkout" : <>commit <code title={commit}>{shortCommit(commit)}</code></>}.
        </p>
      ) : null}
      {view === "start" ? (
        <section className="discover-choices" aria-label="Choose how to start">
          <h1 tabIndex={-1} data-check-destination={review !== undefined ? "" : undefined}>{review === undefined ? layoutHeading : "Review service boundary exceptions"}</h1>
          {review !== undefined && displacedReviewKey === currentReviewKey ? (
            <p className="discover-goals-note" role="status">Check results changed. Review them again.</p>
          ) : null}
          {/* The review replaced the form: its message, such as why Highbay
              couldn’t accept the request, shows here once instead. */}
          {review !== undefined && displacedReviewKey === currentReviewKey && requestSend.message !== null ? (
            <p className="workspace-error" role="alert">{requestSend.message}</p>
          ) : null}
          {review === undefined ? (
            <p className="discover-finding">
              {plain ? "Highbay uses a Goa design to generate API code."
                : <>Highbay groups each service’s Goa design with its code.
                    {example === undefined ? null : <> In {projectName}, one design lives in {example}.</>}</>}
              {" "}{compare}
            </p>
          ) : (
            <div className="discover-evidence">
              <ServiceBoundaryReview review={review} continuingRequest={false} omitHeading omitCommit previewGroups={2}
                disabled={disabled} outputOpen={controller.isOutputOpen(review.baseline.op_id)}
                onOpenFiles={controller.openAffectedFiles} onOpenOutput={controller.openOutput} />
            </div>
          )}
          <div className="discover-goals">
            {canOfferMigration ? <Button ref={migrationButton} variant="secondary" onClick={() => show("migration")}>
              <strong>{migrationLabel} <Icon name="arrow" /></strong>
              <span>{migrationDetail}</span>
            </Button> : null}
            <Button ref={featureButton} variant="secondary" onClick={() => show("feature")}>
              <strong>{featureLabel} <Icon name="arrow" /></strong>
              <span>{featureDetail}</span>
            </Button>
          </div>
          {stopped === undefined ? null : <p className="discover-goals-note">Anything you start on this commit waits until you restart {stopped}.</p>}
        </section>
      ) : view === "feature" ? renderComposer(goalMatchesReview ? review?.baseline.op_id : undefined) : (
        <section>
          <h1 tabIndex={-1}>{review === undefined ? migrationLabel : "Plan service boundary fixes"}</h1>
          <div className="discover-preview">
            {review === undefined ? (
              <>
                {serviceChoice ? <ServiceChoiceSection mainPackages={repository.main_packages} value={service}
                  disabled={disabled || action.pending !== null} requireSelection={serviceRequired} onChange={setService} /> : null}
                <dl>
                  <div>
                    <dt>{plain ? "Review the Goa design on its own" : "Review layout changes on their own"}</dt>
                    <dd>{plain ? "Highbay drafts a Goa design for the program you adopt or the new service you choose."
                      : <>Highbay plans how to move each service’s Goa design beside its code in <code>services/&lt;service&gt;/design/</code>.</>}</dd>
                  </div>
                  <div>
                    <dt>What starts</dt>
                    <dd>{ownerStep !== undefined
                      ? `Highbay saves the migration. Planning waits until you ${ownerStep}.`
                      : startNotice ?? (adoption.next_action === "send_request" ? "Planning starts now." : null)}
                      {" "}You review the plan and approve the files before Highbay applies changes{branch === undefined ? null : <> on <code>{branch}</code></>}.</dd>
                  </div>
                </dl>
              </>
            ) : (
              <>
                <ServiceBoundaryReview review={review} continuingRequest={false} omitHeading omitCommit previewGroups={2}
                  disabled={disabled} outputOpen={controller.isOutputOpen(review.baseline.op_id)}
                  onOpenFiles={controller.openAffectedFiles} onOpenOutput={controller.openOutput} />
                <div className="discover-preview-scope">
                  {serviceChoice ? <ServiceChoiceSection mainPackages={repository.main_packages} value={service}
                    disabled={disabled || action.pending !== null} requireSelection={serviceRequired} onChange={setService} /> : null}
                  <p>
                    {ownerStep !== undefined
                      ? `Highbay saves the migration and waits to plan until you ${ownerStep}.`
                      : `Highbay plans how each affected service can resolve ${review.findings.total === 1 ? "this boundary exception" : "these boundary exceptions"} while preserving existing behavior.${startNotice === undefined ? "" : ` ${startNotice}`}`}
                    {" "}You review the plan and approve the files before Highbay applies changes{branch === undefined ? null : <> on <code>{branch}</code></>}.
                  </p>
                </div>
              </>
            )}
            {action.error === null ? null : <p className="workspace-error" role="alert">{action.error}</p>}
            {branch === undefined ? <p>Switch to a local Git branch to start migration.</p> : null}
            <div className="discover-preview-start">
              <WorkspaceWriteButton type="button" variant={recoveryOffered ? "secondary" : "primary"}
                disabled={disabled || commit === undefined || branch === undefined || serviceRequired || action.pending !== null}
                onClick={() => void startMigration()}>{action.pending === "start" ? "Starting…" : startLabel}</WorkspaceWriteButton>
            </div>
          </div>
        </section>
      )}
      {renderReadiness?.(view !== "feature" && review !== undefined)}
      {comparison === undefined ? null : (
        <DetailPane place="side" title="Compare layouts" returnTo="Discover" returnFocusTo={comparison} onClose={() => setComparison(undefined)}>
          <div className="discover-comparison">
            {plain ? null : <section><h3>Custom Goa layout · this project</h3>
              <p>{outside === undefined ? "The repository does not have the expected project and service design folders."
                : outside.count === 1 ? "One Goa design directory is outside Highbay’s service layout."
                  : `${outside.count} Goa design directories are outside Highbay’s service layout. Here’s one example:`}</p>
              {outside === undefined ? null : <pre><code>{projectName}/{outside.example_dir === "." ? "" : `\n└── ${outside.example_dir}/`}</code></pre>}
              <p>Migrate first so layout moves stay separate from behavior changes, or include the layout move with a feature.</p>
            </section>}
            <section><h3>Highbay layout (Golden Path)</h3>
              <p>Each service has its own folder under <code>services/</code>. Its Goa design lives in the <code>design/</code> subfolder. Adopted services keep their existing entry points.</p>
              <pre><code>{`${projectName}/\n└── services/\n    └── <service>/\n        └── design/`}</code></pre>
              <p>A project that already fits goes straight to feature design after checks. The migration plan shows the exact moves.</p>
            </section>
            <section><h3>Go without a Goa design</h3>
              <p>Highbay uses a Goa design to generate API code and typed clients. You can draft that design around an existing Go program or add a new service alongside it.</p>
            </section>
          </div>
        </DetailPane>
      )}
    </div>
  );
}

// UnsentFeatureDraft gives the owner access to an unrelated draft while a
// standalone migration is active. The composer keeps editing available.
export function UnsentFeatureDraft({ children }: { children: React.ReactNode }) {
  const [open, setOpen] = useState(false);
  const container = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (open) container.current?.querySelector<HTMLElement>("h1[tabindex='-1']")?.focus();
  }, [open]);
  return <div className="discover-opening" ref={container}>
    <LinkButton variant="text" aria-expanded={open} onClick={() => setOpen(!open)}>
      {open ? "Close feature draft" : "Open your unsent feature draft"}
    </LinkButton>
    {open ? children : null}
  </div>;
}
