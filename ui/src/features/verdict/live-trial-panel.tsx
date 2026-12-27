// LiveTrialPanel renders the inline Validate "Try it live" tab without a modal dialog.
// It shows observed endpoints only for the exact candidate commit being validated and never
// auto-starts a build on tab open.
import React from "react";
import type { LiveTargetStatus, LiveTargetTrialRef, ModelConnection, Operations } from "../../types";
import {
  LinkButton, PillSwitch, ProjectChannelAudience, Select, Textarea, TextInput, WorkspaceReloadContext,
  WorkspaceWriteButton,
} from "../../ui";
import { formatVerificationEnvironment } from "./verification-model";

const PROVIDER_LABELS: Readonly<Record<string, string>> = {
  anthropic: "Anthropic",
  openai: "OpenAI",
};

function formatProviderName(provider: string): string {
  return PROVIDER_LABELS[provider] ?? provider;
}

type TrialProvider = NonNullable<Operations["configure_model"]["request"]["provider"]>;
export type TrialModelDraft = { kind: "direct"; provider: TrialProvider; model: string } |
  { kind: "gateway"; address: string };

// LiveTrialDraft preserves in-progress Builder requests and model edits across Validate tab switches.
export interface LiveTrialDraft {
  serviceKey: string;
  words: string;
  modelDraft: TrialModelDraft | null;
}

export interface LiveTrialPanelProps {
  selection: LiveTargetTrialRef;
  live?: LiveTargetStatus;
  nextModel?: ModelConnection;
  builderServices?: readonly string[];
  checking: boolean;
  verified: boolean;
  pending: boolean;
  error?: string;
  notice?: string;
  draft: LiveTrialDraft;
  onChangeDraft: (patch: Partial<LiveTrialDraft>) => void;
  onOpenChannel?: () => void;
  onAsk: (text: string, service?: string) => Promise<boolean>;
  onStop: (candidateCommit: string) => void;
  onConfigure: (model: Operations["configure_model"]["request"]) => void;
}

// LiveTrialPanel matches the observed candidate before showing its endpoints or Stop.
export function LiveTrialPanel({
  selection, live, nextModel, builderServices = [], checking, verified,
  pending, error, notice, draft, onChangeDraft, onOpenChannel, onAsk, onStop, onConfigure,
}: LiveTrialPanelProps) {
  const askAudienceID = React.useId();
  const startAudienceID = React.useId();
  const serviceKey = draft.serviceKey || selection.service_key || "";
  const words = draft.words;
  const modelDraft = draft.modelDraft;
  const setServiceKey = (next: string) => onChangeDraft({ serviceKey: next });
  const setWords = (next: string) => onChangeDraft({ words: next });
  const setModelDraft = (next: TrialModelDraft | null) => onChangeDraft({ modelDraft: next });
  const observed = live?.live_target;
  const running = observed?.state === "running" && observed.candidate_commit === selection.candidate_commit ? observed : undefined;
  const services = running?.services ?? [];
  const availableServiceKeys = services.length > 0
    ? services.map((item) => item.service_key)
    : [...builderServices];
  const requestedSubject = availableServiceKeys.includes(serviceKey)
    ? serviceKey
    : availableServiceKeys.length > 1 && builderServices.length > 1
      ? availableServiceKeys[0]
      : undefined;
  const missingAssignedBuilder = builderServices.length > 1 &&
    (requestedSubject === undefined || !builderServices.includes(requestedSubject));
  const canAskBuilder = !missingAssignedBuilder;
  // canAsk decides the Ask form, its shortcut and its button together. A page
  // from an earlier build keeps the words and sends nothing until Reload.
  const requiresReload = React.useContext(WorkspaceReloadContext) !== undefined;
  const canAsk = !pending && canAskBuilder && !requiresReload && words.trim() !== "";
  const preparing = observed?.state === "starting" && observed.candidate_commit === selection.candidate_commit;
  const askingStart = observed !== undefined && running === undefined && observed.state !== "not_confirmed_stopped" && !preparing;

  return (
    <section id="live-trial-panel" className="trial-panel surface-card" aria-label="Try it live">
      <div className="trial-content">
        {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
        {notice === undefined ? null : <p role="status">{notice}</p>}
        {onOpenChannel === undefined || notice === undefined ? null : (
          <LinkButton variant="text" onClick={onOpenChannel}>Open Project channel</LinkButton>
        )}
        {observed === undefined && error === undefined ? <p role="status">Checking what is running…</p> : null}
        {observed?.state === "not_confirmed_stopped" ? <p role="alert">{observed.message}</p> : null}
        {preparing ? <p role="status">This result is starting.</p> : null}
        {running === undefined ? null : (
          <>
            {checking
              ? <p>The assembled build is running locally{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`} while verification continues.</p>
              : verified
                ? <p>The verified result is running locally{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`}.</p>
                : <p>The assembled build is running locally{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`}.</p>}
            {services.length === 0 ? <p><code>{running.url}</code></p> : (
              <dl className="trial-services">
                {services.map((item) => (
                  <React.Fragment key={item.service_key}>
                    <dt>{item.service_key}</dt>
                    <dd>
                      <code>{item.url}</code>
                      {item.available_prompts.length === 0 ? null : <small>Prompts: {item.available_prompts.join(", ")}</small>}
                    </dd>
                  </React.Fragment>
                ))}
              </dl>
            )}
            {running.prompts.length === 0 ? null : (
              <section className="trial-overrides">
                <h2>Prompt overrides in use</h2>
                <ul>
                  {running.prompts.map((prompt) => (
                    <li key={JSON.stringify([prompt.service_key, prompt.prompt_id])}>
                      {prompt.service_key === undefined ? null : <>{prompt.service_key} · </>}
                      <code>{prompt.prompt_id}</code> · {prompt.version}
                    </li>
                  ))}
                </ul>
              </section>
            )}
            <form className="trial-form" onSubmit={(event) => {
              event.preventDefault();
              if (!canAsk) return;
              void onAsk(words, requestedSubject);
            }}>
              {availableServiceKeys.length < 2 ? null : (
                <label>
                  Service
                  <Select
                    aria-label="Service"
                    value={requestedSubject ?? ""}
                    options={[
                      ...(builderServices.length > 1 ? [] : [{ value: "", label: "Any service" }]),
                      ...availableServiceKeys.map((key) => ({ value: key, label: key })),
                    ]}
                    onValueChange={setServiceKey}
                  />
                </label>
              )}
              {missingAssignedBuilder ? (
                <p role="status">
                  No Builder is assigned to <code>{requestedSubject}</code> in this build.{" "}
                  {onOpenChannel === undefined ? "Use Project channel to coordinate with the agents." : (
                    <LinkButton variant="text" onClick={onOpenChannel}>Ask in Project channel</LinkButton>
                  )}
                </p>
              ) : null}
              <label>
                Ask a Builder to try something and report back
                <Textarea
                  value={words}
                  rows={3}
                  aria-describedby={askAudienceID}
                  disabled={!canAskBuilder}
                  onChange={(event) => setWords(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.nativeEvent.isComposing) return;
                    if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && canAsk) {
                      event.preventDefault();
                      void onAsk(words, requestedSubject);
                    }
                  }}
                />
              </label>
              <ProjectChannelAudience id={askAudienceID} notify={`${trialBuilder(requestedSubject)} and anyone you @mention`} />
              <WorkspaceWriteButton type="submit" variant="primary" disabled={!canAsk}>
                {pending ? "Sending…" : "Ask Builder"}
              </WorkspaceWriteButton>
            </form>
            <WorkspaceWriteButton variant="ghost" disabled={pending} onClick={() => onStop(running.candidate_commit)}>
              {pending ? "Stopping…" : "Stop running result"}
            </WorkspaceWriteButton>
          </>
        )}
        {askingStart ? (
          <>
            {observed.state === "running" ? <p>A different result is running.</p>
              : observed.state === "ended" ? <p>{observed.message}</p>
              : observed.state === "starting" ? <p>Another result is starting.</p>
              : <p>This build isn’t running.</p>}
            {availableServiceKeys.length > 1 ? (
              <label className="trial-service-choice">
                Service
                <Select
                  aria-label="Service"
                  value={requestedSubject ?? availableServiceKeys[0]}
                  options={availableServiceKeys.map((key) => ({ value: key, label: key }))}
                  onValueChange={setServiceKey}
                />
              </label>
            ) : null}
            <ProjectChannelAudience id={startAudienceID} notify={trialBuilder(requestedSubject)} />
            <WorkspaceWriteButton variant="primary" disabled={pending || !canAskBuilder} aria-describedby={startAudienceID} onClick={() => void onAsk("Start this result so I can try it.", requestedSubject)}>
              {pending ? "Sending…" : "Ask a Builder to start it"}
            </WorkspaceWriteButton>
          </>
        ) : null}
        {nextModel === undefined ? null : (
          <TrialModel
            model={nextModel}
            active={running?.active_model}
            pending={pending}
            draft={modelDraft}
            onChangeDraft={setModelDraft}
            onConfigure={onConfigure}
          />
        )}
      </div>
    </section>
  );
}

// trialBuilder names the Builder a trial request notifies: the one assigned
// to service when the request names it, otherwise the build's only Builder.
function trialBuilder(service: string | undefined): string {
  return service === undefined ? "Builder" : "Builder · " + service;
}

// TrialModel edits the model for the next launch and shows the active choice separately.
function TrialModel({ model, active, pending, draft, onChangeDraft, onConfigure }: {
  model: ModelConnection;
  active?: ModelConnection;
  pending: boolean;
  draft: TrialModelDraft | null;
  onChangeDraft: (next: TrialModelDraft | null) => void;
  onConfigure: (model: Operations["configure_model"]["request"]) => void;
}) {
  const saved = model.connection;
  const setDraft = onChangeDraft;
  const choice = draft ?? (saved.kind === "gateway" ? { kind: "gateway", address: saved.gateway_addr }
    : { kind: "direct", provider: saved.kind === "direct" ? saved.provider : "anthropic", model: saved.kind === "direct" ? saved.model_name : "" });
  const current = active?.connection;
  const savedLabel = saved.kind === "none" ? "No model configured"
    : saved.kind === "gateway" ? saved.gateway_addr : `${formatProviderName(saved.provider)} · ${saved.model_name}`;
  const currentLabel = current === undefined ? undefined : current.kind === "none" ? "No model configured"
    : current.kind === "gateway" ? current.gateway_addr : `${formatProviderName(current.provider)} · ${current.model_name}`;
  const valid = choice.kind === "gateway" ? choice.address.trim() !== "" : choice.model.trim() !== "";
  // A page from an earlier build keeps the choice and saves nothing until Reload.
  const requiresReload = React.useContext(WorkspaceReloadContext) !== undefined;
  const canSave = valid && !pending && !requiresReload;
  return (
    <section className="trial-model" aria-label="Model for agents in your app">
      <h3 className="trial-model-heading">Model for agents in your app</h3>
      <div className="trial-model-body">
        {current === undefined ? null : current.kind === "none"
          ? <p>Not configured — agents inside the running app cannot answer until a model is set.</p>
          : <p>In use · {currentLabel}</p>}
        {currentLabel === savedLabel ? null : <p>Next start · {savedLabel}</p>}
        <form className="trial-form" onSubmit={(event) => {
          event.preventDefault();
          if (!canSave) return;
          onConfigure(choice.kind === "gateway" ? { gateway_addr: choice.address.trim() }
            : { provider: choice.provider, model_name: choice.model.trim() });
        }}>
          <div className="trial-connection-group">
            <span>Connection</span>
            <PillSwitch
              label="Connection"
              options={[
                {
                  key: "direct",
                  label: "Provider",
                  selected: choice.kind === "direct",
                  onSelect: () => setDraft({
                    kind: "direct",
                    provider: saved.kind === "direct" ? saved.provider : "anthropic",
                    model: saved.kind === "direct" ? saved.model_name : "",
                  }),
                },
                {
                  key: "gateway",
                  label: "Model gateway",
                  selected: choice.kind === "gateway",
                  onSelect: () => setDraft({
                    kind: "gateway",
                    address: saved.kind === "gateway" ? saved.gateway_addr : "",
                  }),
                },
              ]}
            />
          </div>
          {choice.kind === "gateway" ? (
            <label>
              Gateway address (host:port)
              <TextInput
                placeholder="e.g. 127.0.0.1:8080"
                value={choice.address}
                autoCorrect="off"
                autoCapitalize="none"
                spellCheck={false}
                onChange={(event) => setDraft({ kind: "gateway", address: event.target.value })}
              />
            </label>
          ) : (
            <>
              <label>
                Provider
                <Select
                  aria-label="Provider"
                  value={choice.provider}
                  options={[
                    { value: "anthropic", label: "Anthropic" },
                    { value: "openai", label: "OpenAI" },
                  ]}
                  onValueChange={(provider) => {
                    if (provider === "anthropic" || provider === "openai") setDraft({ ...choice, provider });
                  }}
                />
              </label>
              <label>
                Model name
                <TextInput
                  placeholder="e.g. claude-sonnet-4-5"
                  value={choice.model}
                  autoCorrect="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  onChange={(event) => setDraft({ ...choice, model: event.target.value })}
                />
                <small className="highbay-muted">Uses the API key in Highbay’s environment; keys are never entered or shown here.</small>
              </label>
            </>
          )}
          <WorkspaceWriteButton type="submit" variant="secondary" disabled={!canSave}>
            {pending ? "Saving…" : "Use for next start"}
          </WorkspaceWriteButton>
        </form>
      </div>
    </section>
  );
}
