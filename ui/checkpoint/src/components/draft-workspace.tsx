// draft-workspace.tsx renders Highbay Studio's Moment-0 welcome ("What would
// you like to build?") for empty projects and the "+ New" change prompt view
// when adding another workstream, speaking exclusively in terms of the
// Architect without exposing internal Chorus or terminal plumbing.

import React, { useEffect, useRef } from "react";
import type {
  ChangeList,
  InstalledAgentOption,
  RoleAgentChoice,
  StoryRefreshResult,
  TeamSnapshot,
} from "../types";
import { Alert, Badge, Button, Card } from "./shadcn";

// DraftWorkspaceProps supplies empty-project or new-change state and callbacks.
export interface DraftWorkspaceProps {
  mode: "welcome" | "new_change";
  projectName: string;
  changeList: ChangeList | null;
  storyRefresh: StoryRefreshResult | null;
  teamSnapshot: TeamSnapshot | null;
  promptText: string;
  sending: boolean;
  sendError: string | null;
  primarySubmit: boolean;
  guideChoice: RoleAgentChoice | undefined;
  agentOptions: readonly InstalledAgentOption[] | null;
  agentOptionsLoading: boolean;
  agentOptionsAttempted: boolean;
  agentOptionsError: string | null;
  disabled: boolean;
  onPromptChange: (text: string) => void;
  onSubmitPrompt: () => void;
  onCancelNewChange?: () => void;
  onOpenAgentSettings: () => void;
  onLoadAgentOptions: () => void;
  onRetryAgentOptions: () => void;
}

// describeDraftProgress translates server draft_state and initializing_phase
// into a calm, plain-English progress line while the Architect prepares a plan.
function describeDraftProgress(
  changeList: ChangeList | null,
  storyRefresh: StoryRefreshResult | null,
  architectWorking: boolean,
): { badge: string; detail: string; failed: boolean } | null {
  if (changeList?.initializing_phase !== undefined) {
    return {
      badge: "Setting up project",
      detail: changeList.initializing_phase,
      failed: false,
    };
  }
  switch (changeList?.draft_state) {
    case "initialized":
      return {
        badge: "Project ready",
        detail: "Starter service initialized. The Architect is drafting your first plan.",
        failed: false,
      };
    case "editing":
      return {
        badge: "Drafting plan",
        detail: "The Architect is designing journeys, examples, and service contracts.",
        failed: false,
      };
    case "evaluating_story":
      return {
        badge: "Checking design",
        detail: "Validating the journeys and service contracts before showing your plan.",
        failed: false,
      };
    case "story_ready":
      return {
        badge: "Finishing plan",
        detail: "Design check succeeded. Saving your Change Card…",
        failed: false,
      };
    case "story_failed":
      return {
        badge: "Adjusting design",
        detail:
          storyRefresh?.message ??
          "The Architect is resolving a design check finding before presenting the plan.",
        failed: true,
      };
  }
  if (architectWorking) {
    return {
      badge: "Architect working",
      detail: "Reading your project and preparing a Change Card…",
      failed: false,
    };
  }
  return null;
}

// DraftWorkspaceView renders Moment 0 or "+ New change".
export function DraftWorkspaceView({
  mode,
  projectName,
  changeList,
  storyRefresh,
  teamSnapshot,
  promptText,
  sending,
  sendError,
  primarySubmit,
  guideChoice,
  agentOptions,
  agentOptionsLoading,
  agentOptionsAttempted,
  agentOptionsError,
  disabled,
  onPromptChange,
  onSubmitPrompt,
  onCancelNewChange,
  onOpenAgentSettings,
  onLoadAgentOptions,
  onRetryAgentOptions,
}: DraftWorkspaceProps) {
  const submitRef = useRef<HTMLButtonElement | null>(null);
  const lastCompositionEndAt = useRef<number | null>(null);

  const guideRole = teamSnapshot?.roles.find((r) => r.role === "guide");
  const guideNeedsStart =
    guideRole === undefined ||
    guideRole.state === "not_started" ||
    guideRole.state === "ended";
  const architectWorking =
    guideRole?.state === "starting" || guideRole?.state === "working";

  useEffect(() => {
    if (
      guideNeedsStart &&
      agentOptions === null &&
      !agentOptionsLoading &&
      !agentOptionsAttempted
    ) {
      onLoadAgentOptions();
    }
  }, [
    guideNeedsStart,
    agentOptions,
    agentOptionsLoading,
    agentOptionsAttempted,
    onLoadAgentOptions,
  ]);

  const selectedOption = (agentOptions ?? []).find(
    (opt) => opt.client === guideChoice?.client && opt.program === guideChoice.program
  );

  const progress =
    mode === "welcome"
      ? describeDraftProgress(changeList, storyRefresh, Boolean(architectWorking))
      : null;

  const canSubmit =
    !disabled &&
    !sending &&
    promptText.trim() !== "" &&
    (!guideNeedsStart || selectedOption !== undefined);

  return (
    <Card
      id="highbay-draft-workspace"
      className="highbay-card highbay-welcome-card"
      aria-labelledby="highbay-welcome-heading"
    >
      <div className="highbay-welcome-header">
        <h2 id="highbay-welcome-heading" className="highbay-welcome-title">
          {mode === "welcome"
            ? "What would you like to build?"
            : "What would you like to change?"}
        </h2>
        <p className="highbay-muted">
          {mode === "welcome"
            ? `Describe your goal for ${
                projectName || "this project"
              } in plain English. Your Architect turns it into a clear plan with questions, user journeys, and examples before any code is built.`
            : "Start a new workstream while other changes are planning or building. Your Architect creates a separate plan you can agree and prioritize on the Board."}
        </p>
      </div>

      {progress !== null ? (
        <Alert
          id="highbay-draft-progress"
          variant={progress.failed ? "warning" : "default"}
          role="status"
        >
          <div className="highbay-field-row">
            <Badge variant={progress.failed ? "warning" : "accent"}>{progress.badge}</Badge>
            <span>{progress.detail}</span>
          </div>
          {progress.failed && storyRefresh?.diagnostic ? (
            <details className="highbay-disclosure">
              <summary>Design check details</summary>
              <pre className="highbay-support-pre" tabIndex={0}>
                {storyRefresh.diagnostic}
              </pre>
            </details>
          ) : null}
        </Alert>
      ) : null}

      <form
        id="highbay-welcome-form"
        className="highbay-welcome-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (canSubmit) {
            onSubmitPrompt();
          }
        }}
      >
        <label className="highbay-field-label" htmlFor="highbay-welcome-input">
          <span className="highbay-visually-hidden">
            {mode === "welcome" ? "Describe what to build" : "Describe the new change"}
          </span>
          <textarea
            id="highbay-welcome-input"
            className="shadcn-textarea highbay-input highbay-welcome-textarea"
            rows={4}
            placeholder={
              mode === "welcome"
                ? "For example: Build a personal assistant that triages incoming reminders, respects quiet hours from 9 p.m. to 7 a.m., and summarizes urgent items each morning."
                : "For example: Add webhook delivery retries with exponential backoff and a dead-letter summary endpoint."
            }
            value={promptText}
            disabled={sending}
            onCompositionEnd={(event) => {
              lastCompositionEndAt.current = event.nativeEvent.timeStamp;
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                if (
                  event.nativeEvent.isComposing ||
                  (lastCompositionEndAt.current !== null &&
                    Math.abs(event.nativeEvent.timeStamp - lastCompositionEndAt.current) < 50)
                ) {
                  return;
                }
                event.preventDefault();
                if (canSubmit) {
                  event.currentTarget.form?.requestSubmit(submitRef.current ?? undefined);
                }
              }
            }}
            onInput={(event) => {
              if (event.currentTarget.value !== promptText) {
                onPromptChange(event.currentTarget.value);
              }
            }}
            onChange={(event) => {
              if (event.currentTarget.value !== promptText) {
                onPromptChange(event.currentTarget.value);
              }
            }}
          />
        </label>

        {sendError !== null ? (
          <Alert variant="destructive" role="alert">
            {sendError}
          </Alert>
        ) : null}

        {guideNeedsStart && agentOptionsError !== null ? (
          <Alert variant="warning" role="status">
            <div className="highbay-banner-row">
              <span>Could not detect installed coding agents: {agentOptionsError}</span>
              <Button
                variant="secondary"
                disabled={disabled || agentOptionsLoading}
                onClick={onRetryAgentOptions}
              >
                Retry
              </Button>
            </div>
          </Alert>
        ) : null}

        <div className="highbay-welcome-footer">
          <div className="highbay-welcome-agent-note">
            {guideNeedsStart ? (
              <span className="highbay-muted">
                Architect:{" "}
                <strong>
                  {selectedOption !== undefined
                    ? selectedOption.title +
                      (guideChoice?.model ? " (" + guideChoice.model + ")" : "")
                    : agentOptionsLoading
                    ? "Detecting installed agents…"
                    : "Select an agent"}
                </strong>{" "}
                ·{" "}
                <button
                  type="button"
                  className="highbay-link-btn"
                  disabled={disabled}
                  onClick={onOpenAgentSettings}
                >
                  Change
                </button>
              </span>
            ) : (
              <span className="highbay-muted">Press Cmd+Enter (Ctrl+Enter) or click Plan with Architect.</span>
            )}
          </div>

          <div className="highbay-toolbar-actions">
            {mode === "new_change" && onCancelNewChange !== undefined ? (
              <Button
                id="highbay-cancel-new-change"
                variant="ghost"
                disabled={disabled || sending}
                onClick={onCancelNewChange}
              >
                Cancel
              </Button>
            ) : null}
            <Button
              ref={submitRef}
              id="highbay-welcome-submit"
              type="submit"
              variant={primarySubmit ? "primary" : "secondary"}
              disabled={!canSubmit}
            >
              {sending ? "Sending to Architect…" : "Plan with Architect"}
            </Button>
          </div>
        </div>
      </form>
    </Card>
  );
}
