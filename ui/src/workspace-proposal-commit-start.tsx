// Proposal and agreed-design commit alignment card when a first-use checkout
// moves ahead of a drafted design or still needs checks before building.
import React from "react";
import { ServiceBoundaryReview, ServiceChoiceSection } from "./features/project/adoption-panel";
import {
  adoptionReadinessBadge, currentServiceImports, firstUseBuildAdmitted, needsAdoptionStrategy, needsServiceChoice,
  repositorySetupHeading, shortCommit, type AdoptionService,
} from "./domain/adoption";
import { designStartNotice } from "./domain/start-notice";
import type { WorkspaceAddress } from "./domain/journey";
import { WorkspaceLink, WorkspaceWriteButton } from "./ui";
import type { StudioSnapshot, SubmittedBrief, WorkspaceAdoption } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import { startError, startState, type RequestActions } from "./workspace-brief-controller";
import type { WorkspaceActionAvailability } from "./workspace-route";
import type { WorkspaceBriefStageProps } from "./workspace-adoption-cards";

export interface WorkspaceProposalCommitStartProps {
  brief: SubmittedBrief;
  // snapshot supplies the shown revision's own subject kind and committed
  // repository baseline (repository_document_commit), never brief.delivery.commit
  // or the Changes tab's comparison target (base_commit).
  snapshot: Pick<StudioSnapshot, "subject_kind" | "repository_document_commit">;
  // leadAction is true only when no proposal or build action remains and
  // updating for the current code is the next step.
  leadAction: boolean;
  workspaceAdoption: WorkspaceAdoption;
  adoption: AdoptionController;
  actionAvailability: WorkspaceActionAvailability;
  requestActions: RequestActions;
  savedServiceChoices: Readonly<Record<string, AdoptionService>>;
  onChangeSavedService: (changeID: string, service: AdoptionService) => void;
  onStartSavedBrief: WorkspaceBriefStageProps["onStartSavedBrief"];
  onNavigate: (address: WorkspaceAddress) => void;
}

// WorkspaceProposalCommitStart orients the owner when a proposal or agreed
// design is based on a different commit than the current checkout, or when
// first-use project checks on the current checkout still hold building, keeping
// which commit is in view visible across Start and refresh, and offering Start
// or Work's actual next setup step without replacing the shown revision or
// stacking a second warning Alert.
export function WorkspaceProposalCommitStart({
  brief, snapshot, leadAction, workspaceAdoption, adoption, actionAvailability, requestActions, savedServiceChoices,
  onChangeSavedService, onStartSavedBrief, onNavigate,
}: WorkspaceProposalCommitStartProps): React.ReactElement | null {
  const currentCommit = workspaceAdoption.repository.commit;
  if (currentCommit === undefined) return null;
  const isConfirmed = snapshot.subject_kind === "confirmed";
  if (!isConfirmed && snapshot.subject_kind !== "proposal") return null;
  const canStart = brief.actions.start;
  const designCommit = snapshot.repository_document_commit;
  const differentCommit = designCommit !== undefined && designCommit !== currentCommit;
  const setupStep = canStart || designCommit === undefined || firstUseBuildAdmitted(workspaceAdoption)
    ? undefined
    : repositorySetupHeading(workspaceAdoption) ?? adoptionReadinessBadge(workspaceAdoption).label;
  if (!canStart && !differentCommit && setupStep === undefined) return null;

  const subjectKind: "proposal" | "confirmed" = isConfirmed ? "confirmed" : "proposal";
  const preservedSubject = isConfirmed ? "agreed design" : "proposal";
  const designShort = shortCommit(designCommit);
  const currentShort = shortCommit(currentCommit) ?? currentCommit;
  const review = canStart && workspaceAdoption.next_action === "review_service_imports"
    ? currentServiceImports(workspaceAdoption) : undefined;
  const heading = differentCommit
    ? <>This {preservedSubject} is based on commit <code title={designCommit}>{designShort}</code></>
    : review !== undefined
      ? "Review service boundary exceptions"
      : workspaceAdoption.next_action === "retry_design_dependencies"
        ? "Dependency check failed"
        : workspaceAdoption.next_action === "retry_service_imports"
          ? "Service boundary check failed"
          : workspaceAdoption.next_action === "send_request"
            ? "Current checkout"
            : <>Project checks for commit <code title={currentCommit}>{currentShort}</code></>;

  if (!canStart && setupStep !== undefined) {
    return (
      <div className="brief-delivery">
        <strong>{heading}</strong>
        <p>
          {differentCommit
            ? <>Current checkout <code title={currentCommit}>{currentShort}</code>: Next in Work: {setupStep}. This {preservedSubject} stays unchanged.</>
            : <>Next in Work: {setupStep}.</>}
        </p>
        <div className="workspace-actions">
          <WorkspaceLink variant={leadAction ? "primary" : "accent"} address={{ kind: "project" }} onNavigate={onNavigate}>
            Open in Work
          </WorkspaceLink>
        </div>
      </div>
    );
  }

  if (!canStart) {
    const startedCurrent = brief.delivery !== undefined && brief.delivery.commit === currentCommit &&
      !brief.delivery.planning && brief.delivery.state !== "saved";
    return (
      <div className="brief-delivery">
        <strong>{heading}</strong>
        <p>
          {startedCurrent
            ? brief.delivery?.state === "sending"
              ? <>Saving permission to use commit <code title={currentCommit}>{currentShort}</code> for pending work. This view still shows the {preservedSubject} from commit <code title={designCommit}>{designShort}</code>.</>
              : brief.delivery?.state === "retry"
                ? <>Highbay could not confirm permission for commit <code title={currentCommit}>{currentShort}</code>. This view still shows the {preservedSubject} from commit <code title={designCommit}>{designShort}</code>.</>
                : <>The Architect can use commit <code title={currentCommit}>{currentShort}</code> for pending work. This view still shows the {preservedSubject} from commit <code title={designCommit}>{designShort}</code>.</>
            : <>The repository is currently on commit <code title={currentCommit}>{currentShort}</code>.</>}
        </p>
      </div>
    );
  }

  const changeID = brief.change_id;
  const disabled = actionAvailability !== "available";
  const start = startState(requestActions, changeID);
  const error = startError(requestActions, changeID);
  const showServiceChoice = needsServiceChoice(workspaceAdoption);
  const packages = workspaceAdoption.repository.main_packages;
  const chosenService = savedServiceChoices[changeID] ?? brief.delivery?.service;
  const serviceStillAvailable = chosenService?.type === "new_service" ||
    (chosenService?.type === "existing" && packages.includes(chosenService.value.package_dir));
  const needServiceChoice = showServiceChoice && packages.length > 0 && !serviceStillAvailable;
  const resolvedService = !showServiceChoice ? undefined
    : packages.length === 0 ? { type: "new_service" as const, value: {} }
    : serviceStillAvailable ? chosenService : undefined;
  // This page repeats only a saved choice to design with the request. Any
  // other choice for a module outside the Golden Path belongs to Discover.
  const needsStrategy = needsAdoptionStrategy(workspaceAdoption);
  const strategy = needsStrategy && brief.delivery?.strategy === "adopt_with_request" ? "adopt_with_request" : undefined;
  if (needsStrategy && strategy === undefined) {
    return (
      <div className="brief-delivery">
        <strong>{heading}</strong>
        <p>
          Before the Architect can use commit <code title={currentCommit}>{currentShort}</code>, choose in Discover where Highbay should start. This {preservedSubject} stays unchanged.
        </p>
        <div className="workspace-actions">
          <WorkspaceLink variant={leadAction ? "primary" : "accent"} address={{ kind: "change", id: changeID, discover: true }}
            onNavigate={onNavigate}>
            Choose in Discover
          </WorkspaceLink>
        </div>
      </div>
    );
  }
  const notice = designStartNotice(workspaceAdoption, { carded: true });
  const checksAlreadyPassed = review === undefined && workspaceAdoption.next_action === "send_request";
  const actionLabel = workspaceAdoption.next_action === "retry_design_dependencies"
    ? "Retry dependency check"
    : workspaceAdoption.next_action === "retry_service_imports"
      ? "Retry boundary check"
      : checksAlreadyPassed
        ? "Allow current commit"
        : "Check current commit";
  const actionBusyLabel = workspaceAdoption.next_action === "retry_design_dependencies" ||
    workspaceAdoption.next_action === "retry_service_imports"
    ? "Retrying check…"
    : checksAlreadyPassed
      ? "Saving…"
      : "Starting check…";
  const missingSavedPackage = showServiceChoice && brief.delivery?.service?.type === "existing" &&
    !packages.includes(brief.delivery.service.value.package_dir)
    ? brief.delivery.service.value.package_dir : undefined;
  const reviewStatusLine = review === undefined ? undefined : (
    <>
      {differentCommit ? "Current checkout " : "Commit "}
      <code title={currentCommit}>{currentShort}</code>: tests passed.{" "}
      {review.findings.migration.type === "available"
        ? `Either choice below leaves this ${preservedSubject} unchanged.`
        : `Keeping ${review.findings.total === 1 ? "this exception" : "these exceptions"} leaves this ${preservedSubject} unchanged.`}
    </>
  );

  return (
    <div className="brief-delivery">
      <strong>{heading}</strong>
      {review !== undefined ? null : (
        <p>
          {checksAlreadyPassed ? (
            <>
              Checks on commit <code title={currentCommit}>{currentShort}</code> passed. Allowing it lets the Architect use this commit for pending work while keeping this {preservedSubject} unchanged.
            </>
          ) : (
            <>
              Checking commit <code title={currentCommit}>{currentShort}</code> lets the Architect use it for pending work while keeping this {preservedSubject} unchanged.
            </>
          )}
        </p>
      )}
      {!showServiceChoice && brief.delivery?.service !== undefined ? (
        <p>The current checkout has a serving entry point, so the earlier service choice no longer applies.</p>
      ) : null}
      {missingSavedPackage === undefined ? null : (
        <p>The earlier package <code>{missingSavedPackage}</code> is not in the current checkout.</p>
      )}
      {showServiceChoice ? (
        <ServiceChoiceSection
          mainPackages={packages}
          value={chosenService}
          disabled={disabled || start === "starting"}
          requireSelection={needServiceChoice}
          embedded
          onChange={(service) => onChangeSavedService(changeID, service)}
        />
      ) : null}
      {notice === undefined ? null : <p className="brief-submit-note">{notice}</p>}
      {review !== undefined ? (
        <ServiceBoundaryReview
          review={review}
          continuingRequest
          subjectKind={subjectKind}
          omitHeading
          statusLine={reviewStatusLine}
          leadInspect={leadAction}
          disabled={disabled || start === "held" || needServiceChoice}
          starting={start === "starting"}
          outputOpen={adoption.isOutputOpen(review.baseline.op_id)}
          onNavigate={onNavigate}
          onOpenFiles={adoption.openAffectedFiles}
          onOpenOutput={adoption.openOutput}
          onChoose={(strategy) => onStartSavedBrief(
            changeID, review.baseline.commit, resolvedService, strategy, "start", review.baseline.op_id,
          )}
        />
      ) : (
        <div className="workspace-actions">
          <WorkspaceWriteButton
            variant={leadAction ? "primary" : "secondary"}
            availability={actionAvailability}
            disabled={start === "held" || needServiceChoice}
            busy={start === "starting"}
            busyLabel={actionBusyLabel}
            onClick={() => {
              if (!needServiceChoice) {
                onStartSavedBrief(changeID, currentCommit, resolvedService, strategy, "start");
              }
            }}
          >
            {actionLabel}
          </WorkspaceWriteButton>
        </div>
      )}
      {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
    </div>
  );
}
